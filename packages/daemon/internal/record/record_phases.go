package record

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// HandedOff is a task whose implementer recorded a handoff with no pull request that lets it move.
// Run identifies the stored run at the task's current place, open or ended, and Commit is the
// completion on that step's own phases row.
type HandedOff struct {
	Issue  Issue
	Commit string
	Run    StepRef
}

// EventMark places a Dispatch event in its issue's event log: its sequence on the issue (Seq) and
// Dispatch's time of it (At), each zero when unknown. Dispatch appends an issue's events under the
// issue's row lock, so their sequence is the order they commit in. The time is the start of the
// transaction that wrote the event, so an event can carry a time before that of an event that
// committed ahead of it: only the sequence orders two events for certain.
type EventMark struct {
	Seq int64
	At  time.Time
}

// After says whether m comes after start: by sequence when both carry one, otherwise by time when
// both carry one, strictly, so an event at start's own time is not after it. An m with no sequence
// against a start with one is ordered by their times when both carry a time: such an m comes from a
// read of a Dispatch that does not give the sequence (one older than its migration 0118, which a
// daemon deployed first, a rolling update or a Dispatch rollback can meet), even for a review whose
// row has one, so the times are what orders the two, as before Dispatch kept the sequence. That
// fallback is as blind as it was then: to two transactions that began at one instant, and to one
// that began before the other and committed after it. A start with a sequence and no time is a
// registration's read (its Since), which has no time of its own to compare with, so an m without a
// sequence is never after it. When neither is known on both sides, which comes first cannot be
// told, and m counts as after start, as it did before marks were recorded.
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

// Same says whether m and other can mark the same event: equal sequences when both carry one,
// otherwise equal times when both carry one, otherwise true. A review that a read of Dispatch shows
// with no sequence (one Dispatch recorded before it kept the sequence, or a Dispatch that predates
// it) is still recognised by its time as the one its live event carried.
func (m EventMark) Same(other EventMark) bool {
	switch {
	case m.Seq > 0 && other.Seq > 0:
		return m.Seq == other.Seq
	case !m.At.IsZero() && !other.At.IsZero():
		return m.At.Equal(other.At)
	}
	return true
}

// Merged is m with each part it lacks taken from other. Two reads of one review (Same), one of
// which gave less of its mark, are kept as the fuller one, so a sequence the daemon once knew of a
// review is never lost to a read that did not give it.
func (m EventMark) Merged(other EventMark) EventMark {
	if m.Seq == 0 {
		m.Seq = other.Seq
	}
	if m.At.IsZero() {
		m.At = other.At
	}
	return m
}

// ID is the mark as one number for a fact's event id: the sequence, else the time in Unix
// nanoseconds, else 0.
func (m EventMark) ID() int64 {
	switch {
	case m.Seq > 0:
		return m.Seq
	case !m.At.IsZero():
		return m.At.UnixNano()
	}
	return 0
}

// ReviewRead is the head an agent reviewed and the entry of that review. Entries order reviews
// only within one issue and role; entries of different roles are not comparable.
type ReviewRead struct {
	Head  string `json:"head"`
	Entry int64  `json:"entry"`
}

// PhaseRow is the durable part of a role's work on one place of an issue's task — a step, the
// retro or the merge (StepTask, StepPlace) — or on the issue where it has no plan rows; live claim
// facts are joined for state.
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
	Verdict        string
	Summary        string
	Decision       *ReviewDecision
	ReviewedHead   string
	Reviews        map[claim.Token]ReviewRead
	CompletedAt    time.Time
	Entry          int64
	EntryTask      string
	EntryAwaiting  *Awaiting
	EntryRaisedAt  time.Time
	StepTask       string
	StepPlace      int
}

// Completed says whether the role completed the phase of this row's run: its completion reported a
// commit or named a handoff record, both of which clearing the handoff when the role starts its
// next phase on this row (workflow's clearHandoff) and a new generation (Store.ClearGeneration)
// empty. A later step of the role starts on a row of its own, so this row keeps its step's report.
func (p PhaseRow) Completed() bool {
	return p.HandoffCommit != "" || p.HandoffRecord != ""
}

// PhaseEntry is what a batched read of many issues' architect rows answers for one of them
// (Store.ArchitectEntries): the entry the architect's row names, the moment its raise wrote and
// whether the resume of a root a person answered raised it, which are the three facts of PhaseRow a
// pass over every slot holder reads of a root's architect. RaisedAt is zero on a row no entry has
// been raised on, where Entry is zero too. A phase worker's entry is its run's (Run.Entry).
type PhaseEntry struct {
	Entry    int64
	RaisedAt time.Time
	Resumed  bool
}

// EntriesDiffer is whether entry, the one a claim serves (supervise.Claim.ServingAt, which api's
// claimServes reads), and rowEntry, the one its role stands on (a phase worker's run's entry,
// RunEntry.Entry, as its reader names the run; the architect's row's, PhaseRow.Entry), are both
// set and differ. Either one 0 is nothing to compare, as rule 8 of the workflow core's report
// (core/workflow/doc.go) reads a report's entry against its run's. The owed answer (api's owedBy,
// through PhaseOwed) reads the same comparison here.
func EntriesDiffer(entry, rowEntry int64) bool {
	return entry != 0 && rowEntry != 0 && entry != rowEntry
}

// PhaseOwed is whether a claim that works its issue's phase owes that phase's completion, from
// the facts the record holds of it: serving, the run the claim serves, and generation, the
// issue's; entry, the phase entry the claim serves (serving and entry as
// supervise.Claim.ServingAt reads them), and rowEntry, the one its role stands on (the entry of
// the role's run, RunEntry.Entry); completed, whether the row of that run's step records the role's
// completion (PhaseRow.Completed); mergeForwardHeld, whether a merge forward holds the role
// (MergeForwardHolds, which the caller reads of the issue's pull request at the phase the issue
// stands in); and merged, whether the issue stands in merging with its pull request merged
// (MergedInMerging). It answers false for a claim that serves no run or a run the issue has left,
// for one behind or above its row's entry (EntriesDiffer), for one whose completion the row
// records, for one a merge forward holds and for one whose merging its merged pull request has
// finished, and true otherwise. Whether the claim's role works the phase the issue stands in is
// its caller's to ask first.
//
// It is the one rule the daemon holds a phase worker to wherever it asks whether that worker owes
// its phase (dispatch://INFRA-2746 R1): the owed answer (api's owedBy), which tells the claim's
// session whether it owes its phase; the idle release's reminder hold (workflow's IdleRelease,
// IdleHoldReminder), which keeps a pod for a reminder only of a claim that owes its phase; and
// the backstop of a released or pause-stopped worker (internal/daemon's getsBackstop, read by
// armBackstops, projectPause.stopTx, and the paused cancel and the paused decline of a release),
// which arms no wake for a claim that owes nothing but for two kinds of claim. The other two read
// the owed answer's rule because a claim that owes nothing is reminded of nothing and mostly waits
// on nothing a backstop stands in for: the silence sweep does not nudge a role whose completion
// stands, so a hold on such a claim's reported wake would never end, and a backstop would wake it
// every backstop_minutes to do nothing where any work it gets later comes as a task or a message
// of the daemon's, which wakes the pod once it is sent. The two kinds the backstop keeps each hold
// a task of the issue's run and phase that no turn has confirmed and that nothing else would bring
// the pod back for; getsBackstop is their one statement (with internal/daemon's
// holdsUndeliveredEntryTask and holdsUndeliveredNewsTask).
func PhaseOwed(serving, generation uint64, entry, rowEntry int64, completed, mergeForwardHeld, merged bool) bool {
	return serving != 0 && serving == generation && !EntriesDiffer(entry, rowEntry) && !completed && !mergeForwardHeld && !merged
}
