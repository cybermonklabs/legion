package record

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

type HandedOff struct {
	Issue  Issue
	Commit string
	Run    StepRef
}

type EventMark struct {
	Seq int64
	At  time.Time
}

func (m EventMark) After(start EventMark) bool {
	switch {
	case m.Seq > 0 && start.Seq > 0:
		return m.Seq > start.Seq
	case !m.At.IsZero() && !start.At.IsZero():
		return m.At.After(start.At)
	case start.Seq > 0:
		return false
	}
	return true
}

func (m EventMark) Same(other EventMark) bool {
	switch {
	case m.Seq > 0 && other.Seq > 0:
		return m.Seq == other.Seq
	case !m.At.IsZero() && !other.At.IsZero():
		return m.At.Equal(other.At)
	}
	return true
}

func (m EventMark) Merged(other EventMark) EventMark {
	if m.Seq == 0 {
		m.Seq = other.Seq
	}
	if m.At.IsZero() {
		m.At = other.At
	}
	return m
}

func (m EventMark) ID() int64 {
	switch {
	case m.Seq > 0:
		return m.Seq
	case !m.At.IsZero():
		return m.At.UnixNano()
	}
	return 0
}

type ReviewRead struct {
	Head  string `json:"head"`
	Entry int64  `json:"entry"`
}

type PhaseRow struct {
	Issue          string
	Role           claim.Role
	Claim          claim.Token
	HandoffCommit  string
	Pass           int
	HandoffRecord  string
	HandoffVersion int
	HandoffReport  string
	HandoffSession string
	BackwardMoves  map[string]int
	// StatesSerial is, on the tester's row, the check states serial of the test record its
	// completion of testing wrote (intake.HandoffComplete.StatesSerial): the testing move decides
	// once the daemon holds every state event of the issue through it (Store.StatesFenceReached),
	// and 0, a record written while the issue had no state event, passes that fence at once. The
	// column is null where the row holds no serial: every other row, and a tester's row whose test
	// record named none, which a Dispatch that publishes no check states writes, so the tester's
	// Verdict decides that move instead. The migration that adds the column leaves it null on every
	// row it finds, since the release before decided each by its verdict; the move reads the serial
	// only on a tester's row in testing. The next phase's start clears it with the rest of the
	// handoff, and so does a new generation (ClearGeneration).
	StatesSerial *int64
	Verdict      string
	// ReturnTo is the step of the issue's running task a completion named for the task to return
	// to (intake.HandoffComplete.ReturnTo), by its place in the task, 1 for its first, and 0 where
	// it named none. On the tester's row whose StatesSerial the check states decide by, the states
	// can arrive after the completion, so the step is kept here with it and read when the states
	// fail the step; a pass does not use it. A role the issue's plan defines names it on its fail,
	// which goes back to that step at once. Every completion with no step, and every other row,
	// holds 0. The next phase's start clears it with the rest of the handoff, and so does a new
	// generation (ClearGeneration).
	ReturnTo int
	// FailedTasks is the implementation inputs a completion named as failed, by task id
	// (intake.HandoffComplete.FailedTasks), nil where it named none. On the tester's row the inputs
	// are kept here with the completion and read when the move decides: a pass passes every input of
	// the tester's attestation, and a fail fails the named inputs, or every input where it named
	// none. The next phase's start clears it with ReturnTo, and so does a new generation
	// (ClearGeneration).
	FailedTasks []string
	// TestedHead is, on the tester's row that holds a StatesSerial, the head the check states are
	// read at: the commit the completion named, else the head of the task's own pull request when the
	// workflow core took the completion, and "" where neither was known. Every other row holds "".
	// The next phase's start and a new generation clear it with ReturnTo.
	TestedHead    string
	Summary       string
	Decision      *ReviewDecision
	ReviewedHead  string
	Reviews       map[claim.Token]ReviewRead
	CompletedAt   time.Time
	Entry         int64
	EntryTask     string
	EntryAwaiting *Awaiting
	EntryRaisedAt time.Time
	StepTask      string
	StepPlace     int
}

func (p PhaseRow) Completed() bool {
	return p.HandoffCommit != "" || p.HandoffRecord != ""
}

type PhaseEntry struct {
	Entry    int64
	RaisedAt time.Time
	Resumed  bool
}

func EntriesDiffer(entry, rowEntry int64) bool {
	return entry != 0 && rowEntry != 0 && entry != rowEntry
}

func PhaseOwed(serving, generation uint64, entry, rowEntry int64, completed, merged bool) bool {
	return serving != 0 && serving == generation && !EntriesDiffer(entry, rowEntry) && !completed && !merged
}
