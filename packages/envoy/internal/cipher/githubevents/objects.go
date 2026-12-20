package githubevents

import (
	"time"
)

// Kind is the kind of GitHub object whose answers events keep fresh.
type Kind uint8

const (
	// KindRun is an Actions run, keyed by its id written in decimal with no leading zero.
	KindRun Kind = iota + 1
	// KindCommit is a commit, keyed by its SHA, 40 lower-case hexadecimal characters.
	KindCommit
)

// Object is one object an event moves: its repository, owner/name in lower case, its kind and its
// id, canonical as Kind says, so a route that reads the same object keys it the same way.
type Object struct {
	Repo string
	Kind Kind
	ID   string
}

// Stamp is what the reader knew of an object when a request for it left (Begin): its generation,
// 0 for an object no kept event named, the connection's epoch, the messages dropped so far, and
// the time on the reader's clock.
type Stamp struct {
	Generation, Epoch, Dropped uint64
	At                         time.Time
}

// View is what a store of GitHub's answers reads of the events: a stamp for each fill, whether an
// answer stamped so is still fresh, whether a run's attempt or a job completed, and a hook each
// event that moves an object calls with that object, after its generation moved.
type View interface {
	Begin(o Object) Stamp
	Fresh(o Object, s Stamp, now time.Time) bool
	RunAttemptCompleted(repo string, runID, attempt int64) bool
	JobCompleted(repo string, jobID int64) bool
	OnChange(func(Object))
}

const (
	// CoverageWindow is how recently an event of an object's kind from its repository must have
	// reached the reader for an answer about the object to be fresh: a repository whose events
	// never reach the bus keeps its answers revalidated.
	CoverageWindow = 24 * time.Hour
	// MarkLife is how long a completion mark (RunAttemptCompleted, JobCompleted) lasts after the
	// event that set it.
	MarkLife = 2 * time.Hour
)

// pruneMargin is how long past Limit an object's state is kept after its last event. Every stamp
// taken before that event is then older than Limit, so rule 5 of Fresh already refuses it, and the
// prune cannot bring back the generation it holds.
const pruneMargin = time.Minute

// generation is an object's generation and when its last event reached the reader.
type generation struct {
	gen uint64
	at  time.Time
}

// coverageKey is a repository and a kind of its objects, which coverage keys the last event by.
type coverageKey struct {
	repo string
	kind Kind
}

// completionKey is what a completion mark keys: a run's attempt (run and attempt, job 0) or a job
// (job, run and attempt 0), in its repository. An id is never 0 (canonicalID), so a run's key and a
// job's never meet.
type completionKey struct {
	repo              string
	run, attempt, job int64
}

// timed is a key and when its event reached the reader, an entry of a queue.
type timed[K comparable] struct {
	key K
	at  time.Time
}

// queue holds keys in the order their events reached the reader, the order of their times on a
// clock that does not go back, so the oldest are at its head and a prune reads only what it
// removes and the one entry after.
type queue[K comparable] struct {
	items []timed[K]
	head  int
}

func (q *queue[K]) push(key K, at time.Time) {
	q.items = append(q.items, timed[K]{key: key, at: at})
}

// popWhile removes each entry from the head whose time old reports true, handing it to drop, and
// stops at the first it reports false. It moves the entries left once the head passes half the
// list, so the list holds no more than twice what it keeps.
func (q *queue[K]) popWhile(old func(time.Time) bool, drop func(K, time.Time)) {
	for q.head < len(q.items) && old(q.items[q.head].at) {
		drop(q.items[q.head].key, q.items[q.head].at)
		q.items[q.head] = timed[K]{}
		q.head++
	}
	if q.head > 0 && q.head*2 >= len(q.items) {
		q.items = append(q.items[:0], q.items[q.head:]...)
		q.head = 0
	}
}

// Begin is the stamp of a request for o that leaves now: o's generation, the epoch, the messages
// dropped so far and the time on the reader's clock.
func (r *Reader) Begin(o Object) Stamp {
	r.mu.Lock()
	gen := r.generations[o].gen
	r.mu.Unlock()
	return Stamp{Generation: gen, Epoch: r.epoch.Load(), Dropped: r.dropped(), At: r.clock.Now()}
}

// Fresh reports whether an answer about o stamped s is still fresh at now, which holds only when
// all of these do:
//  1. the reader is connected and settled, as its own handlers last said (Reader.connected,
//     Reader.settle), and its epoch is s's: no settled connect, disconnect, settled reconnect or
//     slow consumer since the stamp, so a stamp taken before every member of the hub could hear
//     the reader's subscriptions (interestSettle) is never fresh;
//  2. no message was dropped since the stamp, which a drop after nats.go's one slow-consumer
//     callback moves, though it moves no epoch;
//  3. o's generation is still s's: no event named o since the stamp, a completion that raced the
//     fill among them;
//  4. an event of o's kind from o's repository reached the reader within CoverageWindow of now;
//  5. now is after s's time, by less than the limit; a limit of 0 answers nothing fresh.
//
// It takes no lock of nats.go's connection, so a reconnect under way never holds it up. It prunes
// the states of objects whose last event is older than the limit and pruneMargin at now first: a
// stamp older than that event is older than the limit, so rule 5 refuses it whatever the prune
// removed.
func (r *Reader) Fresh(o Object, s Stamp, now time.Time) bool {
	if !r.connected.Load() || s.Epoch != r.epoch.Load() || s.Dropped != r.dropped() {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pruneLocked(now)
	if r.generations[o].gen != s.Generation {
		return false
	}
	covered, ok := r.coverage[coverageKey{repo: o.Repo, kind: o.Kind}]
	if !ok || now.Sub(covered) >= CoverageWindow {
		return false
	}
	age := now.Sub(s.At)
	return age > 0 && age < r.limit
}

// RunAttemptCompleted reports whether a completed workflow_run of attempt of run runID of repo
// reached the reader within MarkLife.
func (r *Reader) RunAttemptCompleted(repo string, runID, attempt int64) bool {
	return r.completed(completionKey{repo: repo, run: runID, attempt: attempt})
}

// JobCompleted reports whether a completed workflow_job of job jobID of repo reached the reader
// within MarkLife.
func (r *Reader) JobCompleted(repo string, jobID int64) bool {
	return r.completed(completionKey{repo: repo, job: jobID})
}

// completed reports whether the completion k keys reached the reader within MarkLife.
func (r *Reader) completed(k completionKey) bool {
	now := r.clock.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	at, ok := r.completions[k]
	return ok && now.Sub(at) < MarkLife
}

// OnChange adds hook to the hooks each event that moves an object calls, with that object, after
// its generation moved, on the delivery goroutine of the subscription the event came on and with
// no lock held, in the order they were added.
func (r *Reader) OnChange(hook func(Object)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hooks = append(r.hooks, hook)
}

// pruneLocked deletes the state of each object whose last event is older than the limit and
// pruneMargin at now, and each completion mark older than MarkLife. The caller holds mu.
func (r *Reader) pruneLocked(now time.Time) {
	objects := now.Add(-(r.limit + pruneMargin))
	r.generationOrder.popWhile(func(at time.Time) bool { return at.Before(objects) }, func(o Object, at time.Time) {
		if r.generations[o].at.Equal(at) {
			delete(r.generations, o)
		}
	})
	marks := now.Add(-MarkLife)
	r.completionOrder.popWhile(func(at time.Time) bool { return !at.After(marks) }, func(k completionKey, at time.Time) {
		if r.completions[k].Equal(at) {
			delete(r.completions, k)
		}
	})
}

// record keeps what an event says, received at at: its object's next generation and its
// repository's coverage of the object's kind, and its completion mark, and answers the object it
// moved and the hooks to call with it, which the caller calls once it holds no lock.
func (r *Reader) record(e decoded, at time.Time) (moved *Object, hooks []func(Object)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pruneLocked(at)
	if e.object != nil {
		r.lastGeneration++
		r.generations[*e.object] = generation{gen: r.lastGeneration, at: at}
		r.generationOrder.push(*e.object, at)
		r.coverage[coverageKey{repo: e.object.Repo, kind: e.object.Kind}] = at
		moved, hooks = e.object, r.hooks
	}
	if e.completion != nil {
		r.completions[*e.completion] = at
		r.completionOrder.push(*e.completion, at)
	}
	return moved, hooks
}
