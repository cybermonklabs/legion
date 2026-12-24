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

// the owed answer's rule: a claim that owes nothing is reminded of nothing. A hold on its
// reported wake would never end, and an idle backstop would wake it to do nothing. A later
// task or message can still wake the pod when it is sent. The two kinds the backstop keeps each hold
func PhaseOwed(serving, generation uint64, entry, rowEntry int64, completed, mergeForwardHeld, merged bool) bool {
	return serving != 0 && serving == generation && !EntriesDiffer(entry, rowEntry) && !completed && !mergeForwardHeld && !merged
}
