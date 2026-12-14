package sessions

import (
	"cmp"
	"reflect"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// Step applies one event to the sessions core: the rules of the package documentation, in order.
func Step(l Limits, s State, e Event) (State, []Effect) {
	st := &stepping{l: l, s: clone(s)}
	st.s.Now = max(st.s.Now, e.At)
	st.expire()
	st.apply(e)
	st.settle()
	st.tellFacts()
	st.updateAlarm()
	return st.s, st.effects
}

// stepping is one step under way: the limits, the state it writes and the effects it has emitted,
// each with the id it minted from the state.
type stepping struct {
	l       Limits
	s       State
	effects []Effect
}

func (st *stepping) emit(e Effect) core.EffectID {
	st.s.LastEffect++
	e.ID = st.s.LastEffect
	st.effects = append(st.effects, e)
	if awaitsResult(e.Kind) {
		st.s.Pending = append(st.s.Pending, Pending{ID: e.ID, Kind: e.Kind})
	}
	return e.ID
}

func awaitsResult(k EffectKind) bool {
	switch k {
	case EffectStartSession, EffectStopSession, EffectFreezePod, EffectThawPod, EffectSaveWork, EffectReleasePod,
		EffectRestoreWork, EffectDropSaved:
		return true
	}
	return false
}

func (st *stepping) isDue(t core.Time) bool {
	return t != 0 && st.s.Now >= t
}

// The orders of the deadlines a step expires, numbered as the package documentation numbers them.
const (
	orderRegister int64 = 3
	orderRestop   int64 = 4
	orderHold     int64 = 5
)

type deadline struct {
	at    core.Time
	order int64
	key   string
}

func (st *stepping) expire() {
	var due []deadline
	for _, a := range st.s.Agents {
		if !st.isDue(a.Deadline) {
			continue
		}
		switch {
		case starting(a.Proc):
			due = append(due, deadline{a.Deadline, orderRegister, a.Key})
		case a.Proc == ProcStopping && a.Effect == 0:
			due = append(due, deadline{a.Deadline, orderRestop, a.Key})
		}
	}
	for _, h := range st.s.Holds {
		if st.isDue(h.Until) {
			due = append(due, deadline{h.Until, orderHold, h.Pod})
		}
	}
	slices.SortFunc(due, func(x, y deadline) int {
		return cmp.Or(cmp.Compare(x.at, y.at), cmp.Compare(x.order, y.order), cmp.Compare(x.key, y.key))
	})
	for _, d := range due {
		switch d.order {
		case orderRegister:
			st.registrationDue(d.key)
		case orderRestop:
			st.restopDue(d.key)
		case orderHold:
			st.holdDue(d.key)
		}
	}
}

func (st *stepping) apply(e Event) {
	switch e.Kind {
	case EventDesired:
		st.desired(e.Desired)
	case EventIssueFacts:
		st.issueFacts(e.IssueFacts)
	case EventAdmitted:
		st.admitted(e.Admitted)
	case EventPauseSet:
		st.pauseSet(e.Paused)
	case EventReplacePod:
		st.replacePod(e.ReplacePod)
	case EventDrift:
		st.drift(e.Drift)
	case EventPodSeen:
		st.podSeen(e.PodSeen)
	case EventNeed:
		st.need(e.Need, true)
	case EventNoNeed:
		st.need(e.Need, false)
	case EventRetry:
		st.retry(e.Retry)
	case EventWaitDeclared:
		st.waitDeclared(e.WaitDeclared)
	case EventWaitEnded:
		st.waitEnded(e.WaitEnded)
	case EventWorkPoint:
		st.workPoint(e.WorkPoint)
	case EventForget:
		st.forget(e.Asked)
	case EventStopAsked:
		st.stopAsked(e.Asked)
	case EventEnded:
		st.ended(e.Ended)
	case EventPodEnded:
		for _, x := range e.PodEnded.Ended {
			st.ended(x)
		}
	case EventInventory:
		st.inventory(e.Inventory)
	case EventStale:
		st.stale(e.Stale)
	case EventRegistered:
		st.registered(e.Registered)
	case EventRegisterRefused:
		st.registerRefused(e.RegisterRefused)
	case EventReady:
		st.ready(e.Ready)
	case EventBegin:
		st.begin(e.Effect)
	case EventSpawned, EventStartRefused, EventStopped, EventFrozen, EventThawed, EventSaved, EventReleased,
		EventRestored, EventDropped:
		st.result(e)
	case EventReplace:
		st.replace(e.Replace)
	case EventFail:
		st.fail(e.Fail)
	case EventProgress:
		st.progress(e.Agent)
	case EventWork:
		st.work(e.Agent, e.Work)
	case EventReleaseKept:
		st.releaseKept(e.ReleaseKept)
	}
}

// result applies an effect's result once: a result naming no pending effect changes nothing.
func (st *stepping) result(e Event) {
	var id core.EffectID
	switch e.Kind {
	case EventSpawned:
		id = e.Spawned.Effect
	case EventStartRefused:
		id = e.StartRefused.Effect
	case EventStopped:
		id = e.Stopped.Effect
	case EventFrozen:
		id = e.Frozen.Effect
	case EventThawed:
		id = e.Thawed.Effect
	case EventSaved:
		id = e.Saved.Effect
	case EventReleased:
		id = e.Released.Effect
	case EventRestored:
		id = e.Restored.Effect
	default:
		id = e.Effect
	}
	if !st.takePending(id) {
		return
	}
	switch e.Kind {
	case EventSpawned:
		st.spawned(e.Spawned)
	case EventStartRefused:
		st.startRefused(e.StartRefused)
	case EventStopped:
		st.stopped(e.Stopped)
	case EventFrozen:
		st.frozen(e.Frozen)
	case EventThawed:
		st.thawed(e.Thawed)
	case EventSaved:
		st.saved(e.Saved)
	case EventReleased:
		st.released(e.Released)
	case EventRestored:
		st.restored(e.Restored)
	case EventDropped:
		st.dropped(id)
	}
}

func (st *stepping) pendingAt(id core.EffectID) (int, bool) {
	return slices.BinarySearchFunc(st.s.Pending, id, func(p Pending, id core.EffectID) int { return cmp.Compare(p.ID, id) })
}

func (st *stepping) takePending(id core.EffectID) bool {
	j, ok := st.pendingAt(id)
	if ok {
		st.s.Pending = removed(st.s.Pending, j)
	}
	return ok
}

func (st *stepping) begin(id core.EffectID) {
	if j, ok := st.pendingAt(id); ok {
		st.s.Pending[j].Begun = true
	}
}

// cancel withdraws effect id and says whether that settled it: one not yet begun (or no longer
// pending) leaves Pending at once, and one begun is marked and its result is waited for.
func (st *stepping) cancel(id core.EffectID) bool {
	j, ok := st.pendingAt(id)
	if !ok {
		return true
	}
	if !st.s.Pending[j].Begun {
		st.s.Pending = removed(st.s.Pending, j)
		return true
	}
	st.s.Pending[j].Cancel = true
	return false
}

// settle runs Reconcile until a round leaves the state as it found it, for at most as many rounds as
// there are moves a round can make: three Proc changes an agent, two operation changes an issue.
func (st *stepping) settle() {
	rounds := 3*len(st.s.Agents) + 2*len(st.s.Issues) + 2
	for range rounds {
		before := clone(st.s)
		st.reconcile()
		if reflect.DeepEqual(before, st.s) {
			return
		}
	}
}

func (st *stepping) tellFacts() {
	for i := range st.s.Agents {
		f := st.factsOf(st.s.Agents[i])
		if sameFacts(f, st.s.Agents[i].Told) {
			continue
		}
		st.s.Agents[i].Told = f
		told := f
		told.Owners = slices.Clone(f.Owners)
		st.emit(Effect{Kind: EffectFacts, Facts: AgentFacts{Agent: st.s.Agents[i].Key, Facts: told}})
	}
}

func (st *stepping) updateAlarm() {
	var next core.Time
	consider := func(t core.Time) {
		if t > st.s.Now && (next == 0 || t < next) {
			next = t
		}
	}
	rated := false
	for _, a := range st.s.Agents {
		consider(a.Deadline)
		if a.Proc == ProcDown || a.Proc == ProcFailed {
			consider(a.RetryAt)
		}
		if a.Proc == ProcWaiting {
			rated = rated || !st.exempt(a)
			if st.l.RatePerMinute > 0 && a.OwedSince != 0 {
				consider(a.OwedSince + st.l.RateExemptAfter)
			}
		}
	}
	for _, h := range st.s.Holds {
		consider(h.Until)
	}
	for _, i := range st.s.Issues {
		if i.Op.Phase == PhaseDraining {
			consider(i.Op.DrainBy)
		}
		if i.Op.Phase != PhaseNone && i.Op.Effect == 0 {
			consider(i.Op.RetryAt)
		}
	}
	if st.l.RatePerMinute > 0 && rated {
		iv := core.Time(60000 / st.l.RatePerMinute)
		consider(st.s.RateTAT - core.Time(st.l.RateBurst-1)*iv)
	}
	if st.l.ReplacePerMinute > 0 && st.replacementWaits() {
		iv := core.Time(60000 / st.l.ReplacePerMinute)
		consider(st.s.ReplaceTAT - core.Time(st.l.ReplacePerMinute-1)*iv)
	}
	if next != st.s.Alarm {
		st.s.Alarm = next
		st.emit(Effect{Kind: EffectAlarm, At: next})
	}
}

// clone copies s at every depth, so a step writes no slice of the state it was given.
func clone(s State) State {
	c := s
	c.Issues = slices.Clone(s.Issues)
	for i := range c.Issues {
		c.Issues[i].Owners = slices.Clone(c.Issues[i].Owners)
		c.Issues[i].Drift = slices.Clone(c.Issues[i].Drift)
		c.Issues[i].Op.Manifest = slices.Clone(c.Issues[i].Op.Manifest)
	}
	c.Agents = slices.Clone(s.Agents)
	for i := range c.Agents {
		c.Agents[i].Wants = slices.Clone(c.Agents[i].Wants)
		c.Agents[i].Failures = slices.Clone(c.Agents[i].Failures)
		c.Agents[i].Told.Owners = slices.Clone(c.Agents[i].Told.Owners)
	}
	c.Holds = slices.Clone(s.Holds)
	c.Waits = slices.Clone(s.Waits)
	c.Pending = slices.Clone(s.Pending)
	return c
}

// put is list with v in the place its key sorts to, replacing the element of the same key.
func put[T any](list []T, v T, compare func(T, T) int) []T {
	i, found := slices.BinarySearchFunc(list, v, compare)
	if found {
		list[i] = v
		return list
	}
	return slices.Insert(list, i, v)
}

// removed is list without its element i, nil once empty.
func removed[T any](list []T, i int) []T {
	list = slices.Delete(list, i, i+1)
	if len(list) == 0 {
		return nil
	}
	return list
}

// listed is a copy of list, nil when list is empty.
func listed[T any](list []T) []T {
	if len(list) == 0 {
		return nil
	}
	return slices.Clone(list)
}
