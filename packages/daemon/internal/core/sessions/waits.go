package sessions

import (
	"cmp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// Outcomes of a wait's obligation this core names itself; Close's other outcomes are the causes
// wait_ended carries.
const (
	waitNewWait = "new_wait"
	waitWoken   = "woken"
)

func (st *stepping) waitOf(agent string) (int, bool) {
	return slices.BinarySearchFunc(st.s.Waits, agent, func(w Wait, a string) int { return cmp.Compare(w.Agent, a) })
}

// waitSubject is the Subject of w's obligation: two agents may declare one wait id. A wait id holds
// no "/", so the last "/" splits the subject into agent key and id.
func waitSubject(w Wait) string { return w.Agent + "/" + w.ID }

// wakeTask is the task a wake of w names: its subject and number n, so no two wakes of an agent name
// one task, which the delivery core would take as a repeat while it still holds the first.
func wakeTask(w Wait, n int64) string {
	return "wait:" + waitSubject(w) + ":" + strconv.FormatInt(n, 10)
}

// waitDeclared stores the agent's wait. It opens no obligation while a backlog or a pause holds the
// agent: the wait is kept withdrawn, as one those events withdrew, so no work point tells an owner
// of an issue a person put in backlog or of a project a person paused.
func (st *stepping) waitDeclared(ev WaitDeclared) {
	if ev.For <= 0 || strings.Contains(ev.Wait, "/") {
		return
	}
	i, ok := st.agentAt(ev.Agent)
	if !ok {
		return
	}
	if j, held := st.waitOf(ev.Agent); held {
		st.endWait(j, waitNewWait)
	}
	w := Wait{ID: ev.Wait, Agent: ev.Agent, Run: ev.Run, Until: st.s.Now + ev.For}
	if b := st.blocked(st.s.Agents[i]); b != BlockedBacklog && b != BlockedPaused {
		w.Episode = st.openWait(w)
	}
	st.s.Waits = put(st.s.Waits, w, func(x, y Wait) int { return cmp.Compare(x.Agent, y.Agent) })
}

// openWait opens an obligation of w until w.Until, owed to its issue's first owner, and answers its
// episode.
func (st *stepping) openWait(w Wait) int64 {
	owner := ownerOperator
	if i, ok := st.agentAt(w.Agent); ok && st.s.Agents[i].Issue != "" {
		owner = st.ownerOfIssue(st.s.Agents[i].Issue)
	}
	st.s.LastEpisode++
	st.emit(Effect{Kind: EffectOpen, Open: core.Open{Kind: KindWait, Subject: waitSubject(w), Episode: st.s.LastEpisode, Owner: owner, Until: w.Until}})
	return st.s.LastEpisode
}

// waitEnded ends the agent's wait on a cause wait_ended carries from outside: task, news, fresh or
// run_end. Any other word is refused as received, the wait and its obligation kept: an outside
// woken would end the work with no wake to carry it.
func (st *stepping) waitEnded(ev WaitEnded) {
	switch ev.Cause {
	case WaitEndedTask, WaitEndedNews, WaitEndedFresh, WaitEndedRunEnd:
	default:
		st.emit(Effect{Kind: EffectRefused, Refused: Refusal{Event: EventWaitEnded, Agent: ev.Agent, Wait: ev.Wait, Cause: ev.Cause}})
		return
	}
	j, ok := st.waitOf(ev.Agent)
	if ev.Wait != "" {
		j = slices.IndexFunc(st.s.Waits, func(w Wait) bool { return w.ID == ev.Wait && (ev.Agent == "" || w.Agent == ev.Agent) })
		ok = j >= 0
	}
	if !ok {
		return
	}
	switch ev.Cause {
	case WaitEndedFresh:
		st.s.Waits[j].Due = st.s.Waits[j].Due || st.s.Waits[j].Until <= st.s.Now
	case WaitEndedRunEnd:
		w := st.s.Waits[j]
		st.s.Waits = removed(st.s.Waits, j)
		st.moot(w, core.RunEnd)
	default:
		st.endWait(j, ev.Cause)
	}
}

// endWait removes wait j and closes its obligation, where one is open, with outcome.
func (st *stepping) endWait(j int, outcome string) {
	w := st.s.Waits[j]
	st.s.Waits = removed(st.s.Waits, j)
	if w.Episode != 0 {
		st.emit(Effect{Kind: EffectClose, Close: core.Close{Kind: KindWait, Subject: waitSubject(w), Episode: w.Episode, Outcome: outcome}})
	}
}

func (st *stepping) moot(w Wait, by core.Withdrawal) {
	if w.Episode != 0 {
		st.emit(Effect{Kind: EffectMoot, Moot: core.Moot{Kind: KindWait, Subject: waitSubject(w), Episode: w.Episode, By: by}})
	}
}

// workPoint wakes a wanted, unblocked agent whose wait reached its work point. The wait of any other
// agent stays open, so the composed step tells its owner, and is woken once the agent is wanted and
// unblocked again.
func (st *stepping) workPoint(ev WorkPoint) {
	if ev.Kind != KindWait || ev.Episode == 0 {
		return
	}
	j := slices.IndexFunc(st.s.Waits, func(w Wait) bool { return waitSubject(w) == ev.Subject && w.Episode == ev.Episode })
	if j < 0 {
		return
	}
	if !st.wake(j) {
		st.s.Waits[j].Due = true
	}
}

// wakeDue wakes each due wait whose agent is wanted and unblocked again, in agent order.
func (st *stepping) wakeDue() {
	for j := 0; j < len(st.s.Waits); {
		if st.s.Waits[j].Due && st.wake(j) {
			continue
		}
		j++
	}
}

// wake ends wait j with a wake task when its agent is wanted and not blocked, and says whether it did.
// A blocked agent, its task stopped, gets no deliver obligation for the task, so a wake then would
// close the wait with nothing owed in its place.
func (st *stepping) wake(j int) bool {
	w := st.s.Waits[j]
	i, ok := st.agentAt(w.Agent)
	if !ok || !st.wanted(st.s.Agents[i]) || st.blocked(st.s.Agents[i]) != "" {
		return false
	}
	// The wake's number is the episode it closes; a wake with no open episode takes a number of its
	// own, which opens and closes nothing.
	n := w.Episode
	if n == 0 {
		st.s.LastEpisode++
		n = st.s.LastEpisode
	}
	st.emit(Effect{Kind: EffectWake, Wake: Wake{Task: wakeTask(w, n), Agent: w.Agent, Run: w.Run, Wait: w.ID}})
	st.endWait(j, waitWoken)
	return true
}

// mootWaits withdraws the open waits of the agents in, by by, and keeps them to open again; one
// whose time has passed is due.
func (st *stepping) mootWaits(in func(Agent) bool, by core.Withdrawal) {
	for j := range st.s.Waits {
		w := &st.s.Waits[j]
		i, ok := st.agentAt(w.Agent)
		if !ok || st.s.Agents[i].Issue == "" || !in(st.s.Agents[i]) || w.Episode == 0 {
			continue
		}
		st.moot(*w, by)
		w.Episode = 0
		w.Due = w.Due || w.Until <= st.s.Now
	}
}

// reopenWaits opens again, until the same time, the kept waits of the agents in that neither a
// backlog nor a pause still holds.
func (st *stepping) reopenWaits(in func(Agent) bool) {
	for j := range st.s.Waits {
		w := st.s.Waits[j]
		i, ok := st.agentAt(w.Agent)
		if !ok || st.s.Agents[i].Issue == "" || !in(st.s.Agents[i]) || w.Episode != 0 {
			continue
		}
		if b := st.blocked(st.s.Agents[i]); b == BlockedBacklog || b == BlockedPaused {
			continue
		}
		st.s.Waits[j].Episode = st.openWait(w)
	}
}

// endWaitsAtClose ends every wait of the agents in: its issue closed, so no run is left to owe it.
// One a backlog or a pause withdrew is only dropped, with nothing emitted, as an open obligation of
// it is the only thing to end.
func (st *stepping) endWaitsAtClose(in func(Agent) bool) {
	st.s.Waits = listed(slices.DeleteFunc(st.s.Waits, func(w Wait) bool {
		i, ok := st.agentAt(w.Agent)
		if !ok || !in(st.s.Agents[i]) {
			return false
		}
		st.moot(w, core.RunEnd)
		return true
	}))
}

func (st *stepping) pauseSet(paused bool) {
	was := st.s.Paused
	st.s.Paused = paused
	all := func(Agent) bool { return true }
	switch {
	case paused && !was:
		st.mootWaits(all, core.ProjectPause)
	case !paused && was:
		st.reopenWaits(all)
	}
}
