package delivery

import "github.com/sjawhar/legion/daemon/internal/core"

func restartIgnored(step stepper) stepper {
	return func(l Limits, s State, e Event) (State, []Effect) {
		if e.Kind == EventRestart {
			e = NewTick(e.At)
		}
		return step(l, s, e)
	}
}

func turnOf(obs Obs) Turn {
	return Turn{Agent: agentA, Launch: 1, Obs: obs}
}

func progress(id core.EffectID, agent string) Effect {
	return Effect{ID: id, Kind: EffectProgress, Agent: agent}
}

func askState(id core.EffectID, agent string, launch int64) Effect {
	return Effect{ID: id, Kind: EffectAskState, AskState: AgentLaunch{Agent: agent, Launch: launch}}
}

func obs(conn, frame int64) Obs {
	return Obs{Conn: conn, Frame: frame}
}

func turns() []sequence {
	runningA := runningA()
	stepped := with(runningA, func(s *State) {
		s.Now = 60_000
		s.Sessions[0].Seen, s.Sessions[0].LastStep = obs(1, 7), 60_000
	})
	turnEnded := with(stepped, func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 70_000, 9, 75_000
		a := &s.Sessions[0]
		a.Seen, a.Activity, a.TurnBy = obs(1, 8), ActivityIdle, ""
		s.Tasks[0].Deadline = 75_000
	})
	resultEnded := with(turnEnded, func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 71_000, 12, 0
		s.Sessions[0].Seen = obs(1, 9)
		s.Sessions[0].Told = Work{Quiet: true}
		s.Tasks = nil
	})
	// At the result bound the task is owed again (R7: the worker's own turn ended with it still
	// owed), so a new deliver episode opens (effect 10) before it is sent again.
	resentAtResultBound := with(turnEnded, func(s *State) {
		s.Now, s.LastEffect, s.Alarm, s.LastEpisode = 75_000, 12, 0, 2
		u := &s.Tasks[0]
		u.Phase, u.Sends, u.Effect, u.Inv.LastSend = TaskPrompting, 2, 11, 2
		s.Owed = []Owed{owedDeliver(taskA, 2, taskA)}
		s.Pending = []Pending{{ID: 11, Kind: EffectPrompt}}
	})

	// sawStart is promptingA once a turn started at 2250 before send 1 was answered.
	sawStart := with(promptingA(), func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 2250, 5, 2250+hour
		a := &s.Sessions[0]
		a.Seen, a.Turn, a.Activity, a.TurnAt, a.LastStep, a.TurnBy = obs(1, 5), 1, ActivityTurn, 2250, 2250, taskA
		s.Tasks[0].Inv.SawStart = true
	})
	answeredAfterStart := with(sawStart, func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 2300, 8, 7300
		s.Sessions[0].Entries = []RoleEntry{{Role: "implementer", Given: 1, Served: 1}}
		u := &s.Tasks[0]
		u.Phase, u.Effect, u.Started, u.Inv.Accepted, u.Deadline = TaskRunning, 0, true, true, 7300
		s.Owed, s.Pending = nil, nil
	})
	waitedInTurn := with(answeredAfterStart, func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 7300, 9, 2250+hour
	})
	endedAfterAnswer := with(waitedInTurn, func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 8000, 11, 13_000
		a := &s.Sessions[0]
		a.Seen, a.Activity, a.TurnBy = obs(1, 6), ActivityIdle, ""
		s.Tasks[0].Deadline = 13_000
	})
	resentAfterTurn := with(endedAfterAnswer, func(s *State) {
		s.Now, s.LastEffect, s.Alarm, s.LastEpisode = 13_000, 14, 0, 2
		u := &s.Tasks[0]
		u.Phase, u.Sends, u.Effect, u.Inv.LastSend = TaskPrompting, 2, 13, 2
		s.Owed = []Owed{owedDeliver(taskA, 2, taskA)}
		s.Pending = []Pending{{ID: 13, Kind: EffectPrompt}}
	})

	// The early-end case: the prompt's turn starts and ends before its accepted answer.
	beganA := with(promptingA(), func(s *State) {
		s.Now = 2240
		s.Pending[0].Begun = true
	})
	startedBeforeAnswer := with(beganA, func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 2250, 5, 2250+hour
		a := &s.Sessions[0]
		a.Seen, a.Turn, a.Activity, a.TurnAt, a.LastStep, a.TurnBy = obs(1, 1), 1, ActivityTurn, 2250, 2250, taskA
		s.Tasks[0].Inv.SawStart = true
	})
	endedBeforeAnswer := with(startedBeforeAnswer, func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 2260, 7, 0
		a := &s.Sessions[0]
		a.Seen, a.Activity, a.TurnBy = obs(1, 2), ActivityIdle, ""
	})
	answeredAfterEnd := with(endedBeforeAnswer, func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 2300, 10, 7300
		a := &s.Sessions[0]
		a.Seen, a.Entries = obs(1, 3), []RoleEntry{{Role: "implementer", Given: 1, Served: 1}}
		u := &s.Tasks[0]
		u.Phase, u.Effect, u.Started, u.Inv.Accepted, u.Deadline = TaskRunning, 0, true, true, 7300
		s.Owed, s.Pending = nil, nil
	})
	resentAfterEnd := with(answeredAfterEnd, func(s *State) {
		s.Now, s.LastEffect, s.Alarm, s.LastEpisode = 7300, 13, 0, 2
		u := &s.Tasks[0]
		u.Phase, u.Sends, u.Effect, u.Inv.LastSend = TaskPrompting, 2, 12, 2
		s.Owed = []Owed{owedDeliver(taskA, 2, taskA)}
		s.Pending = []Pending{{ID: 12, Kind: EffectPrompt}}
	})

	// The stream-order case: agentA alone, frame 4 of connection 1 the newest seen.
	seen := with(idleA(), func(s *State) { s.Sessions[0].Seen = obs(1, 4) })
	inTurn := func(base State, now core.Time, last core.EffectID, alarm core.Time, o Obs, turn int64) State {
		return with(base, func(s *State) {
			s.Now, s.LastEffect, s.Alarm = now, last, alarm
			a := &s.Sessions[0]
			a.Seen, a.Turn, a.Activity, a.TurnAt, a.LastStep = o, turn, ActivityTurn, now, now
			a.Told = Work{Busy: true, Owes: true}
		})
	}
	turn1 := inTurn(seen, 2000, 2, 2000+hour, obs(1, 5), 1)
	idled := with(turn1, func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 4000, 5, 0
		a := &s.Sessions[0]
		a.Seen, a.Activity, a.Told = obs(1, 6), ActivityIdle, Work{Quiet: true}
	})
	turn2 := inTurn(idled, 5000, 7, 5000+hour, obs(1, 7), 2)
	reconnected := with(turn2, func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 7000, 10, 0
		a := &s.Sessions[0]
		a.Seen, a.Activity, a.Asked, a.Told = obs(2, 0), ActivityUnknown, 8, Work{Busy: true}
		s.Pending = []Pending{{ID: 8, Kind: EffectAskState}}
	})
	turn3 := inTurn(reconnected, 8000, 12, 8000+hour, obs(2, 2), 3)

	// restartedA is acceptedA after a restart at 3000: the accepted task in doubt until 3000 +
	// ResultBound, and the session's activity asked (effect 6).
	restartedA := with(acceptedA(), func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 3000, 7, 8000
		a := &s.Sessions[0]
		a.Activity, a.Asked, a.Seen = ActivityUnknown, 6, Obs{}
		u := &s.Tasks[0]
		u.Doubt, u.Deadline = true, 8000
		s.Pending = []Pending{{ID: 6, Kind: EffectAskState}}
	})
	answeredIdle := with(restartedA, func(s *State) {
		s.Now = 4000
		a := &s.Sessions[0]
		a.Activity, a.Asked, a.Seen = ActivityIdle, 0, obs(1, 1)
		s.Pending = nil
	})
	doubtResent := with(answeredIdle, func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 8000, 9, 0
		u := &s.Tasks[0]
		u.Doubt, u.Phase, u.Sends, u.Effect, u.Inv.LastSend = false, TaskPrompting, 2, 8, 2
		s.Pending = []Pending{{ID: 8, Kind: EffectPrompt}}
	})

	// replayed is resentA once the shim answered send 2 from its record with a replayed start: the
	// task confirmed (effects 8, 9) and its result bound armed (effect 10).
	replayed := with(resentA(), func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 123_000, 10, 128_000
		a := &s.Sessions[0]
		a.Seen, a.Entries = obs(1, 6), []RoleEntry{{Role: "implementer", Given: 1, Served: 1}}
		u := &s.Tasks[0]
		u.Phase, u.Started, u.Deadline = TaskRunning, true, 128_000
		s.Owed = nil
	})
	replayAnswered := with(replayed, func(s *State) {
		s.Now, s.Tasks[0].Effect, s.Pending = 123_100, 0, nil
	})
	replayEnded := with(replayAnswered, func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 123_200, 13, 0
		s.Sessions[0].Seen, s.Sessions[0].Told = obs(1, 7), Work{Quiet: true}
		s.Tasks = nil
	})

	return []sequence{
		{
			name: "a replayed start confirms a resent task once and arms its result bound, and the answer after it keeps it running",
			control: "a replayed start arms no result bound, so the stale turn-wait deadline sends the task again at the next " +
				"event; or the answer after it moves the running task back to accepted",
			start: resentA(),
			steps: []step{
				{NewTurnStarted(123_000, Turn{Agent: agentA, Launch: 1, Obs: obs(1, 6), Replay: true, Task: taskA}), replayed,
					[]Effect{closeDeliver(8, taskA, 1), started(9, agentA, taskA, 1), alarm(10, 128_000)}},
				{NewPromptAnswer(123_100, PromptAnswer{Effect: 6, Obs: obs(1, 5), Outcome: AnswerAccepted}), replayAnswered, nil},
				{NewPromptResult(123_200, ran(2, obs(1, 7))), replayEnded, []Effect{
					ended(11, agentA, taskA, 1, true, assignment()), work(12, agentA, Work{Quiet: true}), alarm(13, 0)}},
			},
		},
		{
			name:    "an accepted prompt's turn confirms its task once, and the result after the turn ends it",
			control: "the result of a task its turn already confirmed confirms it again: a second task_started",
			start:   acceptedA(),
			steps: []step{
				{NewTurnStarted(3000, turnOf(obs(1, 6))), runningA, []Effect{closeDeliver(6, taskA, 1), started(7, agentA, taskA, 1)}},
				{NewStepSeen(60_000, turnOf(obs(1, 7))), stepped, nil},
				{NewTurnEnded(70_000, turnOf(obs(1, 8))), turnEnded, []Effect{progress(8, agentA), alarm(9, 75_000)}},
				{NewPromptResult(71_000, ran(1, obs(1, 9))), resultEnded, []Effect{
					ended(10, agentA, taskA, 1, true, assignment()), work(11, agentA, Work{Quiet: true}), alarm(12, 0)}},
			},
		},
		{
			name:    "a running task whose turn ended with no result is sent again at its result bound, in the same invocation",
			control: "turn_ended arms no result bound, so the task waits for a result that never comes",
			start:   acceptedA(),
			steps: []step{
				{NewTurnStarted(3000, turnOf(obs(1, 6))), runningA, []Effect{closeDeliver(6, taskA, 1), started(7, agentA, taskA, 1)}},
				{NewStepSeen(60_000, turnOf(obs(1, 7))), stepped, nil},
				{NewTurnEnded(70_000, turnOf(obs(1, 8))), turnEnded, []Effect{progress(8, agentA), alarm(9, 75_000)}},
				{NewTick(75_000), resentAtResultBound, []Effect{openDeliver(10, taskA, 2, core.DeliverBound),
					promptA(11, 1, 1, 2, "d1"), alarm(12, 0)}},
			},
		},
		{
			name:    "a turn that starts before its prompt is answered confirms the task only at the answer",
			control: "a start before the answer confirms the prompting task at once",
			start:   promptingA(),
			steps: []step{
				{NewTurnStarted(2250, turnOf(obs(1, 5))), sawStart, []Effect{alarm(5, 2250+hour)}},
				{NewPromptAnswer(2300, PromptAnswer{Effect: 4, Obs: obs(1, 4), Outcome: AnswerAccepted}), answeredAfterStart,
					[]Effect{closeDeliver(6, taskA, 1), started(7, agentA, taskA, 1), alarm(8, 7300)}},
			},
		},
		{
			name: "a turn that starts and ends before its prompt's accepted answer leaves a result bound, at which the " +
				"task is sent again in the same invocation",
			control: "an answer that confirms a turn it saw start arms no result bound, so a lost result holds the " +
				"task running for ever",
			start: promptingA(),
			steps: []step{
				{NewBegin(2240, 4), beganA, nil},
				{NewTurnStarted(2250, turnOf(obs(1, 1))), startedBeforeAnswer, []Effect{alarm(5, 2250+hour)}},
				{NewTurnEnded(2260, turnOf(obs(1, 2))), endedBeforeAnswer, []Effect{progress(6, agentA), alarm(7, 0)}},
				{NewPromptAnswer(2300, PromptAnswer{Effect: 4, Obs: obs(1, 3), Outcome: AnswerAccepted}), answeredAfterEnd,
					[]Effect{closeDeliver(8, taskA, 1), started(9, agentA, taskA, 1), alarm(10, 7300)}},
				{NewTick(7300), resentAfterEnd, []Effect{openDeliver(11, taskA, 2, core.DeliverBound),
					promptA(12, 1, 1, 2, "d1"), alarm(13, 0)}},
			},
		},
		{
			name: "the result bound an answer arms during its turn waits while the turn runs, and the turn's end arms " +
				"it again",
			control: "expiry 7 does not read the activity, so the task goes back to the queue during its own turn",
			start:   answeredAfterStart,
			steps: []step{
				{NewTick(7300), waitedInTurn, []Effect{alarm(9, 2250+hour)}},
				{NewTurnEnded(8000, turnOf(obs(1, 6))), endedAfterAnswer, []Effect{progress(10, agentA), alarm(11, 13_000)}},
				{NewTick(13_000), resentAfterTurn, []Effect{openDeliver(12, taskA, 2, core.DeliverBound),
					promptA(13, 1, 1, 2, "d1"), alarm(14, 0)}},
			},
		},
		{
			name: "an old start changes no clock, a duplicate end does not idle a newer turn, and a state answer older " +
				"than a turn's start changes nothing",
			control: "stream events skip the observation order: each applies whatever frame it carries",
			start:   seen,
			steps: []step{
				{NewTurnStarted(2000, turnOf(obs(1, 5))), turn1, []Effect{work(1, agentA, Work{Busy: true, Owes: true}), alarm(2, 2000+hour)}},
				{NewTurnStarted(3000, turnOf(obs(1, 5))), with(turn1, func(s *State) { s.Now = 3000 }), nil},
				{NewTurnEnded(4000, turnOf(obs(1, 6))), idled, []Effect{progress(3, agentA), work(4, agentA, Work{Quiet: true}), alarm(5, 0)}},
				{NewTurnStarted(5000, turnOf(obs(1, 7))), turn2, []Effect{work(6, agentA, Work{Busy: true, Owes: true}), alarm(7, 5000+hour)}},
				{NewTurnEnded(6000, turnOf(obs(1, 6))), with(turn2, func(s *State) { s.Now = 6000 }), nil},
				{NewConnected(7000, Connected{Agent: agentA, Launch: 1, Conn: 2}), reconnected,
					[]Effect{askState(8, agentA, 1), work(9, agentA, Work{Busy: true}), alarm(10, 0)}},
				{NewTurnStarted(8000, turnOf(obs(2, 2))), turn3, []Effect{work(11, agentA, Work{Busy: true, Owes: true}), alarm(12, 8000+hour)}},
				{NewAgentState(9000, AgentState{Effect: 8, Obs: obs(2, 1)}), with(turn3, func(s *State) {
					s.Now, s.Sessions[0].Asked, s.Pending = 9000, 0, nil
				}), nil},
			},
		},
		{
			name: "a restart doubts an accepted task and forgets the stream's watermark, and at the doubt's bound the task " +
				"is sent again in the same invocation",
			control: "restart leaves an accepted task undoubted, its turn wait standing; or keeps Seen, so the new " +
				"connection's first answer is read as old",
			start: acceptedA(),
			steps: []step{
				{NewRestart(3000), restartedA, []Effect{askState(6, agentA, 1), alarm(7, 8000)}},
				{NewAgentState(4000, AgentState{Effect: 6, Obs: obs(1, 1)}), answeredIdle, nil},
				{NewTick(8000), doubtResent, []Effect{promptA(8, 1, 1, 2, "d1"), alarm(9, 0)}},
			},
		},
	}
}
