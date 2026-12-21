package workflow

import (
	"fmt"
	"slices"
	"strings"
)

// What a testing move that waits waits for, as the tester's notice names it (Notice.WaitsFor).
const (
	// WaitsForFence is Dispatch's state events through the serial of the tester's test record,
	// some of which the record does not hold yet.
	WaitsForFence = "fence"
	// WaitsForSet is the tested head's set of checks, which the record does not hold.
	WaitsForSet = "set"
	// WaitsForChecks is the states of the checks the judgement waits for.
	WaitsForChecks = "checks"
	// WaitsForHead is a GitHub read of the pull request answered after the tester's report, which
	// says whether it left the tested head: each check the move waits for is a CI check such a read
	// would fail.
	WaitsForHead = "head"
	// WaitsForHeadUnread is WaitsForHead once the read the move asked for ended at its bound with
	// no read GitHub answered.
	WaitsForHeadUnread = "head-unread"
	// WaitsForFenceUnmet is WaitsForFence once its bound passed with the states through the serial
	// still not held.
	WaitsForFenceUnmet = "fence-unmet"
	// WaitsForTestedHead is a report that named no commit while the task's own pull request named
	// no head either, so no head holds the states the move would read.
	WaitsForTestedHead = "tested-head"
	// WaitsForTaskWait is a report whose task waits for something of its own (its agent, its join),
	// which no check state ends: the move decides the report once the task no longer waits.
	WaitsForTaskWait = "task-wait"
)

// testingMove is one wait or one move back of the testing move at the tested Head: a wait names
// what it waits for (WaitsFor), the fence's Serial and the report's Record, the checks whose states
// it waits for (Waiting) and those of them whose CI job has not ended (NotEnded; every other check
// of Waiting has no state), for a wait for the head the head the record holds (Recorded), and
// whether its bound passed (Bound); a move back has no WaitsFor and names each check that does not
// pass (Failing). Its sentence is the words of the task the work goes back with and of the owner's
// notice, so the words and the notice's fields are one value.
type testingMove struct {
	Head     string
	WaitsFor string
	Serial   int64
	Record   string
	Waiting  []string
	NotEnded []string
	Recorded string
	Bound    bool
	Failing  []FailingCheck
}

// sentence is the move in words, written from its fields alone.
func (m testingMove) sentence() string {
	if m.Bound {
		bound := m
		bound.Bound = false
		return "at the bound of its wait the move still holds the task in testing, and nothing moves it until the wait ends: " + bound.sentence()
	}
	switch m.WaitsFor {
	case WaitsForFence:
		return fmt.Sprintf("the move waits for Dispatch's check states through serial %d at %s", m.Serial, m.Head)
	case WaitsForSet:
		return "the move waits for Dispatch's states at " + m.Head
	case WaitsForChecks:
		named := make([]string, len(m.Waiting))
		for i, check := range m.Waiting {
			named[i] = check + " (state missing)"
			if slices.Contains(m.NotEnded, check) {
				named[i] = check + " (CI job not ended)"
			}
		}
		return "the move waits for the states of " + strings.Join(named, ", ") + " at " + m.Head
	case WaitsForHead:
		return "the move waits for a read of the pull request after the tester's report: the tester tested " + m.Head +
			", the record holds " + m.Recorded + ", and " + strings.Join(m.Waiting, ", ") + " have not ended at " + m.Head
	case WaitsForHeadUnread:
		return "the move could not read the pull request after the tester's report, so it holds the task: the tester tested " + m.Head +
			", the record holds " + m.Recorded + ", and " + strings.Join(m.Waiting, ", ") + " have not ended at " + m.Head
	case WaitsForFenceUnmet:
		return fmt.Sprintf("the move holds the task in testing: test record %s names check states serial %d, and at its bound the daemon still holds "+
			"no state event of the issue through it, so nothing has decided the tester's step at %s; an event that reaches serial %d decides it then",
			m.Record, m.Serial, m.Head, m.Serial)
	case WaitsForTestedHead:
		return fmt.Sprintf("the move holds the task in testing: the tester's report on test record %s named no commit, and the task's own pull request "+
			"named no head when it was taken, so no head holds the check states that decide the step, and nothing moves the task", m.Record)
	case WaitsForTaskWait:
		return fmt.Sprintf("the task waits for %s, and the check states at %s decide the tester's report once it no longer does", m.Recorded, m.Head)
	}
	named := make([]string, len(m.Failing))
	for i, check := range m.Failing {
		named[i] = failingWords(check)
	}
	return "these checks do not pass at " + m.Head + ": " + strings.Join(named, "; ")
}

// failingWords is a failing check as a task and a notice's reason name it: its id and its state,
// then its reason in parentheses where it has one, and the moved-to head where the move stopped
// waiting for CI.
func failingWords(c FailingCheck) string {
	if c.MovedTo != "" {
		separator := ""
		if c.Reason != "" {
			separator = "; "
		}
		return c.Check + ": " + c.State + " (" + c.Reason + separator + "the pull request moved to " + c.MovedTo + ")"
	}
	if c.Reason == "" {
		return c.Check + ": " + c.State
	}
	return c.Check + ": " + c.State + " (" + c.Reason + ")"
}

// testingOnMainWords tells the owner that the check states fail work that is already on main, the
// task's own where failed is empty, else the failed inputs: no step sends such work back, so the
// failing checks move nothing.
func testingOnMainWords(issue, task string, failed []string, m testingMove) string {
	if len(failed) == 0 {
		return fmt.Sprintf("the check states fail task %s of %s at %s, and its work is already on main, so it is not sent back and nothing moves: %s",
			task, issue, m.Head, m.sentence())
	}
	return fmt.Sprintf("the check states fail task %s of %s at %s, and the work of every input the fail names (%s) is already on main, so no "+
		"input is sent back and nothing moves: %s", task, issue, m.Head, strings.Join(failed, ", "), m.sentence())
}
