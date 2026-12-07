package jobs

import (
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity"
)

// pool is one declared runner pool as the model runs it: its declaration, which of its slots are
// taken and how many are free, its ready jobs in the order they take free slots (ready time, then
// identity), and the competing repositories' recorded jobs that hold its slots.
type pool struct {
	decl     capacity.PoolDeclaration
	busy     []bool
	free     int
	ready    []*waiter
	occupied []Occupied
}

// waiter is one job waiting for a slot of a pool: the moment it became ready, its identity, and the
// job instance or competing recorded job it is.
type waiter struct {
	ready    time.Time
	id       string
	instance *instance
	occupant *occupant
}

// wait puts a ready job in its place among the pool's ready jobs.
func (p *pool) wait(w *waiter) {
	at, _ := slices.BinarySearchFunc(p.ready, w, compareWaiters)
	p.ready = slices.Insert(p.ready, at, w)
}

// drop takes a ready job instance that has not started out of the pool's ready jobs: a job
// cancelled while queued takes no slot.
func (p *pool) drop(in *instance) {
	p.ready = slices.DeleteFunc(p.ready, func(w *waiter) bool { return w.instance == in })
}

// take gives the lowest free slot of the pool.
func (p *pool) take() int {
	slot := slices.Index(p.busy, false)
	p.busy[slot] = true
	p.free--
	return slot
}

// release frees a slot at its holder's effective end.
func (p *pool) release(slot int) {
	p.busy[slot] = false
	p.free++
}

// slotID is the runner slot's identity: its pool's and its number, from 1.
func (p *pool) slotID(slot int) string {
	return p.decl.PoolID + "/" + strconv.Itoa(slot+1)
}

// dispatch starts, in each pool in turn, each ready job a free slot is there for, in the pool's
// order: never more running than the pool has slots.
func (m *Model) dispatch() {
	for _, p := range m.pools {
		for p.free > 0 && len(p.ready) > 0 {
			w := p.ready[0]
			p.ready = p.ready[1:]
			slot := p.take()
			if w.instance != nil {
				m.start(w.instance, slot)
				continue
			}
			m.occupantStart(w.occupant, slot)
		}
	}
}

// occupant is one competing recorded job as the model runs it: its record, its pool, the moment it
// asks for a slot (its recorded start, or the run's start for one running already there), the slot
// it holds and the moment it took it, once it has one, the moment its run's clock frees that slot
// at, whether it has, and the places of its readiness and start records.
type occupant struct {
	o          *Occupied
	pool       *pool
	asks       time.Time
	slot       int
	started    time.Time
	until      time.Time
	ended      bool
	readyPlace int
	startPlace int
}

// id is the competing job's identity among a pool's jobs.
func (o *occupant) id() string {
	return "occupancy|" + o.o.Repository + "|" + strconv.FormatInt(o.o.JobID, 10)
}

// occupantStart puts a competing job on its slot now, to its recorded end, later by as long as it
// waited for the slot.
func (m *Model) occupantStart(o *occupant, slot int) {
	o.slot, o.started = slot, m.clock.Now()
	o.until = o.o.End.Add(o.started.Sub(o.asks))
	o.startPlace = m.emitOccupant(sim.EventJobStarted, o, time.Time{}, new(o.readyPlace))
	m.push(&action{at: o.until, kind: actOccupantEnd, occupant: o, cause: o.startPlace})
}

// occupantEnd frees a competing job's slot at its end.
func (m *Model) occupantEnd(o *occupant) {
	o.ended = true
	o.pool.release(o.slot)
	m.emitOccupant(sim.EventJobEnded, o, m.clock.Now(), new(o.startPlace))
}

// emitOccupant records a competing job's readiness, at its recorded start, a recorded root, and
// its start and end on a slot, each caused by the record before it (cause): a recorded job, its own
// record its source. It answers the record's place.
func (m *Model) emitOccupant(kind sim.CapacityEventKind, o *occupant, ended time.Time, cause *int) int {
	record := &sim.JobRecord{
		Instance: o.id(), Name: o.o.Name, Pool: o.pool.decl.PoolID, ReadyAt: o.o.Start, EndedAt: ended,
		SlotReleased: kind == sim.EventJobEnded, Source: &sim.JobSource{RunID: o.o.RunID, RunAttempt: o.o.RunAttempt, JobID: o.o.JobID},
	}
	recorded := o.o.Start
	switch kind {
	case sim.EventJobStarted:
		record.Slot, record.StartedAt = o.pool.slotID(o.slot), o.started
	case sim.EventJobEnded:
		record.Slot, record.StartedAt, recorded = o.pool.slotID(o.slot), o.started, o.o.End
		if o.o.Outcome != "" {
			record.Outcome, record.OutcomeFit = o.o.Outcome, "the recorded job's own conclusion"
		}
	}
	return m.clock.Emit(sim.CapacityEvent{Kind: kind, RecordedAt: recorded, Provenance: sim.ProvenanceRecorded, Repo: o.o.Repository, Cause: cause,
		Source: o.o.Repository + "/jobs/" + strconv.FormatInt(o.o.JobID, 10), Job: record})
}
