package sim

import (
	"math/rand/v2"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// This file holds the hook the spec's R5 needs: where a run takes each length and each outcome
// of the work from. A run of a recorded window takes them from that window's own record (R2).
// A forecast of a held-out window takes every one of them from models fitted on the other
// windows, and reads from the held-out window only its arrivals with their priorities and
// ranks, its dependencies and its queues' entries of other projects. The models themselves are
// fitted in internal/sim/fit, which this package does not import: a run is given one value
// that answers each draw (Options.Lengths).

// Drawn is one kind of value a run takes from the models in place of the record. A run's output
// names each kind it drew from, with where the lengths came from and how many draws it made
// (Report.Distributions).
type Drawn string

const (
	// DrawnSegment is the length of one work segment.
	DrawnSegment Drawn = "a work segment's length"
	// DrawnSendBack is the send-back that follows a work segment, and its cause.
	DrawnSendBack Drawn = "a send-back and its cause"
	// DrawnStay is one stay of a pull request in a merge queue, with its outcome, which a
	// merge rule that keeps the record's own exits reads.
	DrawnStay Drawn = "a stay in a merge queue and its outcome"
	// DrawnGroupRun is the run of one group a merge queue built: how long it ran and whether
	// its checks failed.
	DrawnGroupRun Drawn = "a merge group's run and its result"
	// DrawnRemoval is the cause a merge queue removed a pull request by.
	DrawnRemoval Drawn = "the cause of a removal from a merge queue"
	// DrawnReEnter is the time a pull request a queue removed takes to enter it again.
	DrawnReEnter Drawn = "the time a removed pull request takes to enter the queue again"
	// DrawnAnswer is the time a person takes to answer an ask.
	DrawnAnswer Drawn = "the time a person takes to answer"
	// DrawnConflictLoop is the conflict loop a decision of R2 adds to an issue's work.
	DrawnConflictLoop Drawn = "the conflict loop a decision adds"
)

// Lengths is where a run takes each length and each outcome of the work from, in place of the
// record: the models R5's forecast fits on the other windows. A run that is given none keeps
// the record's own (Options.Lengths).
//
// Every method answers, whatever the models hold: a forecast that fell back on the held-out
// window for a phase or a repository its models say nothing of would read that window's own
// lengths, which R5 forbids. A model with nothing to draw from answers the zero value.
type Lengths interface {
	// Segment is the length of one work segment of the phase in: one segment of that phase
	// the models were fitted on, taken whole, its turns and its outcome with it. The models
	// hold each phase's segments by their outcome too, and a reader of a fit sees each such
	// group; a draw of a phase is a draw over all of them, since the outcome of the work a
	// forecast is about to run is itself an outcome the models give.
	Segment(in phase.Phase, draw *rand.Rand) time.Duration
	// SendBack is the cause of the send-back that follows a work segment of the phase in, and
	// "" where none follows it.
	SendBack(in phase.Phase, draw *rand.Rand) string
	// Stay is how long a pull request of the repository repo stays in its merge queue and
	// whether the stay ends in a merge, which a merge rule that keeps the record's own exits
	// reads. other says the pull request belongs to another project, whose entries are
	// fitted apart.
	Stay(repo string, other bool, draw *rand.Rand) (stays time.Duration, merged bool)
	// GroupRun is how long one group of the repository's merge queue runs and whether its
	// checks fail, which a merge rule that builds groups reads (Queue.Run).
	GroupRun(repo string, draw *rand.Rand) (runs time.Duration, failed bool)
	// Removal is the cause a merge queue of repo removed a pull request by.
	Removal(repo string, draw *rand.Rand) string
	// ReEnter is how long a pull request that the merge queue of repo removed waits before it
	// enters that queue again.
	ReEnter(repo string, draw *rand.Rand) time.Duration
	// Answer is how long a person takes to answer an ask.
	Answer(draw *rand.Rand) time.Duration
	// From says where the lengths of one kind of draw came from, as a run's output names a
	// distribution it drew from (Distribution.From).
	From(kind Drawn) string
}
