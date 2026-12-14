package sessions

import (
	"cmp"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// Outcomes and withdrawals of a wait's obligation this core names itself; the others are the
// causes wait_ended carries.
const (
	waitNewWait   = "new_wait"
	waitWoken     = "woken"
	waitNotWanted = "not wanted"
)

func (st *stepping) waitOf(agent string) (int, bool) {
	return slices.BinarySearchFunc(st.s.Waits, agent, func(w Wait, a string) int { return cmp.Compare(w.Agent, a) })
}

func (st *stepping) waitDeclared(ev WaitDeclared) {
	if ev.For <= 0 {
		return
	}
	i, ok := st.agentAt(ev.Agent)
	if !ok {
		return
	}
	if j, ok := st.waitOf(ev.Agent); ok {
		st.endWait(j, waitNewWait)
	}
	w := Wait{ID: ev.Wait, Agent: ev.Agent, Run: ev.Run, WakeAt: st.s.Now + ev.For}
	st.s.LastEpisode++
	w.Episode = st.s.LastEpisode
	owner := ownerOperator
	if a := st.s.Agents[i]; a.Issue != "" {
		owner = st.ownerOfIssue(a.Issue)
	}
	st.emit(Effect{Kind: EffectOpen, Open: core.Open{Kind: KindWait, Subject: w.ID, Episode: w.Episode, Owner: owner, Until: w.WakeAt}})
	st.s.Waits = put(st.s.Waits, w, func(x, y Wait) int { return cmp.Compare(x.Agent, y.Agent) })
}

func (st *stepping) waitEnded(ev WaitEnded) {
	j, ok := st.waitOf(ev.Agent)
	if ev.Wait != "" {
		j = slices.IndexFunc(st.s.Waits, func(w Wait) bool { return w.ID == ev.Wait && (ev.Agent == "" || w.Agent == ev.Agent) })
		ok = j >= 0
	}
	if ok {
		st.endWait(j, ev.Cause)
	}
}

// endWait removes wait j and closes its obligation with outcome.
func (st *stepping) endWait(j int, outcome string) {
	w := st.s.Waits[j]
	st.s.Waits = removed(st.s.Waits, j)
	st.emit(Effect{Kind: EffectClose, Close: core.Close{Kind: KindWait, Subject: w.ID, Episode: w.Episode, Outcome: outcome}})
}

// workPoint ends the wait whose obligation reached its work point: a wanted agent is woken, and an
// agent no longer wanted owes nothing.
func (st *stepping) workPoint(ev WorkPoint) {
	if ev.Kind != KindWait {
		return
	}
	j := slices.IndexFunc(st.s.Waits, func(w Wait) bool { return w.ID == ev.Subject && w.Episode == ev.Episode })
	if j < 0 {
		return
	}
	w := st.s.Waits[j]
	i, ok := st.agentAt(w.Agent)
	if ok && st.wanted(st.s.Agents[i]) {
		st.emit(Effect{Kind: EffectWake, Wake: Wake{Task: "wait:" + w.ID, Agent: w.Agent, Run: w.Run, Wait: w.ID}})
		st.endWait(j, waitWoken)
		return
	}
	st.s.Waits = removed(st.s.Waits, j)
	st.emit(Effect{Kind: EffectMoot, Moot: core.Moot{Kind: KindWait, Subject: w.ID, Episode: w.Episode, By: waitNotWanted}})
}
