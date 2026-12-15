package delivery

import "github.com/sjawhar/legion/daemon/internal/core"

func (st *stepping) turnStarted(ev Turn) {
	si, ok := st.session(ev.Agent)
	if !ok || st.s.Sessions[si].Launch != ev.Launch {
		return
	}
	if ev.Replay {
		st.replayedStart(si, ev)
		return
	}
	if !st.s.Sessions[si].Up || !st.observe(si, ev.Obs) {
		return
	}
	sess := &st.s.Sessions[si]
	sess.Turn++
	sess.Activity, sess.TurnAt, sess.LastStep = ActivityTurn, st.s.Now, st.s.Now
	sess.PromptFailures, sess.PromptRetires, sess.TurnBy = 0, 0, ""
	for ti, u := range st.s.Tasks {
		if u.Agent != ev.Agent || (u.Phase != TaskPrompting && u.Phase != TaskAccepted) || u.Inv.ID == 0 || u.Inv.Launch != ev.Launch {
			continue
		}
		sess.TurnBy = u.ID
		if u.Inv.Accepted {
			st.s.Tasks[ti].Phase = TaskRunning
			st.confirm(ti)
		} else {
			st.s.Tasks[ti].Inv.SawStart = true
		}
		return
	}
}

// replayedStart is the shim's replay of the start of a task's turn that already ran, answering a
// resend from its record: it confirms the task and changes nothing of the session but its watermark.
// The replayed turn is over, so the result bound runs from it.
func (st *stepping) replayedStart(si int, ev Turn) {
	if !st.observe(si, ev.Obs) {
		return
	}
	ti, ok := st.taskOfID(ev.Agent, ev.Task)
	if !ok {
		return
	}
	u := &st.s.Tasks[ti]
	if u.Inv.ID == 0 || u.Inv.Launch != ev.Launch ||
		(u.Phase != TaskPrompting && u.Phase != TaskAccepted && u.Phase != TaskRunning) {
		return
	}
	u.Deadline = st.s.Now + st.l.ResultBound
	u.Phase = TaskRunning
	st.confirm(ti)
}

func (st *stepping) turnEnded(ev Turn) {
	si, ok := st.session(ev.Agent)
	if !ok || st.s.Sessions[si].Launch != ev.Launch || !st.observe(si, ev.Obs) || ev.Replay {
		return
	}
	sess := &st.s.Sessions[si]
	sess.Activity = ActivityIdle
	if ti, ok := st.taskOfID(ev.Agent, sess.TurnBy); ok && st.s.Tasks[ti].Phase == TaskRunning {
		st.s.Tasks[ti].Deadline = st.s.Now + st.l.ResultBound
	}
	sess.TurnBy = ""
	st.emit(Effect{Kind: EffectProgress, Agent: ev.Agent})
	st.carryShown(ev.Agent, ev.Launch)
}

func (st *stepping) stepSeen(ev Turn) {
	si, ok := st.session(ev.Agent)
	if !ok || st.s.Sessions[si].Launch != ev.Launch || st.s.Sessions[si].Activity != ActivityTurn || !st.observe(si, ev.Obs) {
		return
	}
	st.s.Sessions[si].LastStep = st.s.Now
}

func (st *stepping) connected(ev Connected) {
	si, ok := st.session(ev.Agent)
	if !ok || st.s.Sessions[si].Launch != ev.Launch || ev.Conn <= st.s.Sessions[si].Seen.Conn {
		return
	}
	st.s.Sessions[si].Seen = Obs{Conn: ev.Conn}
	st.s.Sessions[si].Activity = ActivityUnknown
}

func (st *stepping) agentState(ev AgentState) {
	if !st.takePending(ev.Effect) {
		return
	}
	for si := range st.s.Sessions {
		if st.s.Sessions[si].Asked != ev.Effect {
			continue
		}
		st.s.Sessions[si].Asked = 0
		if st.observe(si, ev.Obs) {
			st.s.Sessions[si].Activity = ActivityIdle
			if ev.Streaming {
				st.s.Sessions[si].Activity = ActivityTurn
			}
		}
		return
	}
}

func (st *stepping) restart() {
	for si := range st.s.Sessions {
		st.s.Sessions[si].Activity, st.s.Sessions[si].TurnBy, st.s.Sessions[si].Seen = ActivityUnknown, "", Obs{}
	}
	for ti := range st.s.Tasks {
		u := &st.s.Tasks[ti]
		if u.Phase == TaskAccepted || u.Phase == TaskRunning {
			u.Doubt, u.Deadline = true, st.s.Now+st.l.ResultBound
		}
	}
}

func (st *stepping) activityReported(ev Background) {
	if si, ok := st.session(ev.Agent); ok && st.s.Sessions[si].Launch == ev.Launch {
		st.s.Sessions[si].Background = ev.Running
	}
}

// compactAsked compacts the conversation of a ready, idle session with no task beyond the queue.
func (st *stepping) compactAsked(ev CompactAsked) {
	si, ok := st.session(ev.Agent)
	if !ok {
		return
	}
	sess := st.s.Sessions[si]
	if !sess.Facts.Ready || !sess.Up || sess.Activity != ActivityIdle {
		return
	}
	for _, u := range st.s.Tasks {
		if u.Agent == ev.Agent && u.Phase != TaskQueued {
			return
		}
	}
	id := st.emitAwaited(Effect{Kind: EffectCompact, Compact: Compact{Agent: ev.Agent, Launch: sess.Launch, Request: ev.Request}})
	st.s.Sessions[si].Compact, st.s.Sessions[si].Activity = id, ActivityCompacting
}

// compactEnded ends a compaction. A good one is a fresh context, so a task waiting out its
// provider-error ladder goes at once.
func (st *stepping) compactEnded(id core.EffectID, ok bool) {
	if !st.takePending(id) {
		return
	}
	for si := range st.s.Sessions {
		sess := &st.s.Sessions[si]
		if sess.Compact != id {
			continue
		}
		sess.Compact, sess.Activity = 0, ActivityIdle
		if !ok {
			return
		}
		for ti := range st.s.Tasks {
			if u := &st.s.Tasks[ti]; u.Agent == sess.Agent && u.Phase == TaskQueued {
				u.SendAt, u.ProviderErrors = 0, 0
			}
		}
		return
	}
}
