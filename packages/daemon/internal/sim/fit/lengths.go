package fit

import (
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim"
)

// This file is the models as a run reads them (sim.Lengths): the pools each draw is made
// from, built once for a forecast rather than at each draw. Every draw answers, whatever the
// models hold: a forecast that fell back on the held-out window would read a length of the
// window it is about, which R5 forbids.

// lengths is one forecast's reading of the models.
type lengths struct {
	models Models
	// segments is every work segment of each phase, its length with the stretches of it a
	// worker was in a turn (sim.Stretches), and anySegment them all, which a phase the models
	// hold none of draws from.
	segments   map[phase.Phase][]sim.Work
	anySegment []sim.Work
	// sendBacks is the chance of a send-back after a segment of each phase, with the share
	// of each cause among them.
	sendBacks map[phase.Phase]sendBackChance
	// queues is each repository's merge queue, by the repository and whether the pull request
	// belongs to another project; anyQueue stands for a repository the models hold none of.
	queues   map[queueKey]*queuePool
	anyQueue *queuePool
	// checks is the lengths of every check of every repository, which a queue whose model
	// holds no group run at all gives a group the length of.
	checks []time.Duration
	// answers is the times a person took to answer.
	answers []time.Duration
}

// sendBackChance is the chance that a send-back follows a segment of one phase, the cause it
// takes and the phase it moves the work back to: the causes in order with the running share of
// each, so that one draw picks one, and the moves of each cause with how many went to each
// phase.
type sendBackChance struct {
	chance float64
	causes []CauseCount
	moves  []MoveCount
	sent   int
}

// queuePool is one merge queue as a draw reads it: the lengths of the stays that merged and of
// those that were removed, the runs of the groups the queue built, the causes of the removals
// and the times a removed pull request took to enter again.
type queuePool struct {
	merged  []time.Duration
	removed []time.Duration
	runs    []GroupRun
	groups  []time.Duration
	causes  []CauseCount
	removes int
	reEnter []time.Duration
	stays   int
}

// newLengths reads the models into the pools a forecast draws from.
func newLengths(m Models) *lengths {
	l := &lengths{
		models:    m,
		segments:  map[phase.Phase][]sim.Work{},
		sendBacks: map[phase.Phase]sendBackChance{},
		queues:    map[queueKey]*queuePool{},
	}
	for _, each := range m.Segments {
		for _, outcome := range each.Outcomes {
			for at, length := range outcome.Lengths {
				work := sim.Work{Length: length.Duration()}
				if at < len(outcome.Turns) {
					work.Turns = sim.Stretches(outcome.Turns[at])
				}
				l.segments[each.Phase] = append(l.segments[each.Phase], work)
				l.anySegment = append(l.anySegment, work)
			}
		}
	}
	for _, each := range m.SendBacks {
		chance := sendBackChance{causes: each.Causes, moves: each.Moves}
		for _, cause := range each.Causes {
			chance.sent += cause.Count
		}
		chance.chance = share(float64(chance.sent), float64(each.Segments))
		l.sendBacks[each.Phase] = chance
	}
	l.anyQueue = &queuePool{}
	for _, each := range m.Queues {
		pool := &queuePool{causes: each.Causes}
		for _, length := range each.Merged {
			pool.merged = append(pool.merged, length.Duration())
		}
		for _, length := range each.Removed {
			pool.removed = append(pool.removed, length.Duration())
		}
		pool.runs = append(pool.runs, each.Groups...)
		for _, group := range each.Groups {
			pool.groups = append(pool.groups, group.Length.Duration())
		}
		for _, length := range each.ReEnter {
			pool.reEnter = append(pool.reEnter, length.Duration())
		}
		pool.stays = len(pool.merged) + len(pool.removed)
		for _, cause := range each.Causes {
			pool.removes += cause.Count
		}
		l.queues[queueKey{repo: each.Repo, other: each.Other}] = pool
		l.anyQueue.merged = append(l.anyQueue.merged, pool.merged...)
		l.anyQueue.removed = append(l.anyQueue.removed, pool.removed...)
		l.anyQueue.runs = append(l.anyQueue.runs, pool.runs...)
		l.anyQueue.groups = append(l.anyQueue.groups, pool.groups...)
		l.anyQueue.reEnter = append(l.anyQueue.reEnter, pool.reEnter...)
		l.anyQueue.stays += pool.stays
		l.anyQueue.removes += pool.removes
		for _, cause := range each.Causes {
			addCauses(&l.anyQueue.causes, cause.Cause, cause.Count)
		}
	}
	for _, each := range m.Checks {
		for _, length := range each.Lengths {
			l.checks = append(l.checks, length.Duration())
		}
	}
	for _, each := range m.Answers {
		l.answers = append(l.answers, each.Duration())
	}
	return l
}

// Segment is one work segment of the phase in, its length and its turns: one segment of that
// phase the models hold, taken whole, and one of any phase where they hold none of it. Models
// with no segment at all give a segment of no length.
func (l *lengths) Segment(in phase.Phase, draw *rand.Rand) sim.Work {
	pool := l.segments[in]
	if len(pool) == 0 {
		pool = l.anySegment
	}
	if len(pool) == 0 {
		return sim.Work{}
	}
	return pool[draw.IntN(len(pool))]
}

// SendBack is the cause of the send-back that follows a work segment of the phase in, drawn by
// the chance the models give that phase, and "" where none follows it; and the phase it moves
// the work back to, drawn by the share of the moves of that cause the models hold that went to
// each phase, "" where they hold none.
func (l *lengths) SendBack(in phase.Phase, draw *rand.Rand) (string, phase.Phase) {
	chance, held := l.sendBacks[in]
	if !held || chance.sent == 0 || draw.Float64() >= chance.chance {
		return "", ""
	}
	cause := drawCause(chance.causes, chance.sent, draw)
	return cause, drawMove(chance.moves, cause, draw)
}

// drawMove is the phase a send-back of the cause moves the work back to, drawn by the share of
// the moves of that cause that went to each phase, and "" where moves holds none of it. A cause
// whose moves all went to one phase takes no draw.
func drawMove(moves []MoveCount, cause string, draw *rand.Rand) phase.Phase {
	total, kinds, to := 0, 0, phase.Phase("")
	for _, move := range moves {
		if move.Cause == cause {
			total, kinds, to = total+move.Count, kinds+1, move.To
		}
	}
	if kinds <= 1 {
		return to
	}
	at := draw.IntN(total)
	for _, move := range moves {
		if move.Cause != cause {
			continue
		}
		if at < move.Count {
			return move.To
		}
		at -= move.Count
	}
	return to
}

// Stay is how long a pull request of the repository stays in its merge queue and whether the
// stay ends in a merge: a stay the models hold, and, where they hold none of that outcome,
// the run of one group of that queue, which is what a stay rests on. A merge rule that builds
// the queue's own groups reads none of this and decides the stay itself (GroupRun).
func (l *lengths) Stay(repo string, other bool, draw *rand.Rand) (time.Duration, bool) {
	pool := l.pool(repo, other)
	if pool.stays == 0 {
		return drawOne(pool.groups, draw), true
	}
	if draw.IntN(pool.stays) < len(pool.merged) {
		return drawStay(pool.merged, pool.groups, draw), true
	}
	return drawStay(pool.removed, pool.groups, draw), false
}

// GroupRun is how long one group of the repository's merge queue runs and whether its checks
// fail: one group run the models hold of that queue, one of any queue where they hold none of
// it, and one of the repository's checks where they hold no group run at all.
func (l *lengths) GroupRun(repo string, draw *rand.Rand) (time.Duration, bool) {
	for _, runs := range [][]GroupRun{l.pool(repo, false).runs, l.anyQueue.runs} {
		if len(runs) > 0 {
			each := runs[draw.IntN(len(runs))]
			return each.Length.Duration(), each.Failed
		}
	}
	return drawOne(l.checks, draw), false
}

// Removal is the cause a merge queue of repo removed a pull request by, drawn by the share
// each cause took of the removals the models hold.
func (l *lengths) Removal(repo string, draw *rand.Rand) string {
	pool := l.pool(repo, false)
	if pool.removes == 0 {
		pool = l.anyQueue
	}
	return drawCause(pool.causes, pool.removes, draw)
}

// ReEnter is how long a pull request the queue removed waits before it enters that queue
// again.
func (l *lengths) ReEnter(repo string, draw *rand.Rand) time.Duration {
	pool := l.pool(repo, false)
	if len(pool.reEnter) == 0 {
		pool = l.anyQueue
	}
	return drawOne(pool.reEnter, draw)
}

// Answer is how long a person takes to answer an ask.
func (l *lengths) Answer(draw *rand.Rand) time.Duration { return drawOne(l.answers, draw) }

// From says where the lengths of one kind of draw came from, which a run's output names beside
// the draws it made.
func (l *lengths) From(kind sim.Drawn) string {
	switch kind {
	case sim.DrawnSegment:
		return fmt.Sprintf("the %d work segments of the windows the models were fitted on", len(l.anySegment))
	case sim.DrawnSendBack:
		return fmt.Sprintf("the send-backs of those %d work segments", len(l.anySegment))
	case sim.DrawnStay:
		return fmt.Sprintf("the %d stays in a merge queue of those windows", l.anyQueue.stays)
	case sim.DrawnGroupRun:
		return fmt.Sprintf("the %d runs of a merge group of those windows", len(l.anyQueue.runs))
	case sim.DrawnRemoval:
		return fmt.Sprintf("the %d removals from a merge queue of those windows", l.anyQueue.removes)
	case sim.DrawnReEnter:
		return fmt.Sprintf("the %d times a removed pull request took to enter a queue again", len(l.anyQueue.reEnter))
	case sim.DrawnAnswer:
		return fmt.Sprintf("the %d answers of a person of those windows", len(l.answers))
	case sim.DrawnConflictLoop:
		return fmt.Sprintf("the %d conflict loops of those windows", len(l.models.Loops))
	}
	return "the models"
}

// pool is the merge queue model of the repository, and the model over every repository where
// the models hold none of it.
func (l *lengths) pool(repo string, other bool) *queuePool {
	if pool, held := l.queues[queueKey{repo: repo, other: other}]; held && pool.stays > 0 {
		return pool
	}
	return l.anyQueue
}

// drawCause is one cause drawn by the share it took of total draws, and no cause at all where
// total is none: the causes stand in order, each taking as many of the draws as its count.
func drawCause(causes []CauseCount, total int, draw *rand.Rand) string {
	if total == 0 {
		return ""
	}
	at := draw.IntN(total)
	for _, cause := range causes {
		if at < cause.Count {
			return cause.Cause
		}
		at -= cause.Count
	}
	return causes[len(causes)-1].Cause
}

// drawStay is one length of the stays pool, and one run of a group where that pool is empty:
// a stay of a queue that ended no such way rests on the run the queue made for it.
func drawStay(stays, groups []time.Duration, draw *rand.Rand) time.Duration {
	if len(stays) > 0 {
		return stays[draw.IntN(len(stays))]
	}
	return drawOne(groups, draw)
}

// drawOne is one length of the pool, and no length at all for an empty pool.
func drawOne(pool []time.Duration, draw *rand.Rand) time.Duration {
	if len(pool) == 0 {
		return 0
	}
	return pool[draw.IntN(len(pool))]
}

// Drawn is what a run takes from models fitted on other windows: the conflict model it decides
// a conflict question git cannot answer by, the conflict loops a decision that finds a conflict
// the record held none of draws from, and the pools it draws each length and each outcome of
// the work from. A forecast's own run and `legion-sim run --models` each give them to
// sim.Options. The loops are never nil, even for models of windows that hold no whole conflict
// loop, whose file holds none: a run reads nil loops as none given and draws its own window's
// (sim.Options.Loops), which R5 forbids a forecast.
func Drawn(m Models) (sim.ConflictModel, []sim.ConflictLoop, sim.Lengths) {
	return m.Conflicts, append([]sim.ConflictLoop{}, m.Loops...), newLengths(m)
}
