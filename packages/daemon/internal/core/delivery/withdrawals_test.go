package delivery

import "github.com/sjawhar/legion/daemon/internal/core"

func dropMoots(step stepper) stepper {
	return func(l Limits, s State, e Event) (State, []Effect) {
		next, effects := step(l, s, e)
		var kept []Effect
		for _, eff := range effects {
			if eff.Kind != EffectMoot {
				kept = append(kept, eff)
			}
		}
		return next, kept
	}
}

func mootDeliver(id core.EffectID, task string, episode int64, by core.Withdrawal) Effect {
	return Effect{ID: id, Kind: EffectMoot, Moot: core.Moot{Kind: KindDeliver, Subject: deliverSubject(agentA, task), Episode: episode, By: by}}
}

const phaseMoved = "the phase moved on"

// busyA is agentA in a turn of its own since 500, holding nothing: a task for it waits queued.
func busyA() State {
	return with(idleA(), func(s *State) {
		s.Alarm = 500 + hour
		a := &s.Sessions[0]
		a.Activity, a.Turn, a.TurnAt, a.LastStep, a.Told = ActivityTurn, 1, 500, 500, Work{Busy: true, Owes: true}
	})
}

// queuedBehindTurn is busyA once taskA came at 2000: queued behind the turn, its deliver obligation opened
// (effect 1, episode 1) and agentA's work told (effect 2).
func queuedBehindTurn() State {
	return with(busyA(), func(s *State) {
		s.Now, s.LastEffect, s.LastSeq, s.LastEpisode = 2000, 2, 1, 1
		a := &s.Sessions[0]
		a.Entries, a.Told = []RoleEntry{{Role: "implementer", Given: 1}}, Work{Busy: true, Owes: true, Queued: true}
		s.Tasks = []Task{queuedA()}
		s.Owed = []Owed{owedDeliver(taskA, 1, taskA)}
	})
}

func queuedBehindTurnEffects() []Effect {
	return []Effect{openDeliver(1, taskA, 1, core.DeliverBound), work(2, agentA, Work{Busy: true, Owes: true, Queued: true})}
}

func withdrawals() []sequence {
	withdrawnQueued := with(queuedBehindTurn(), func(s *State) {
		s.Now, s.LastEffect = 2100, 4
		s.Sessions[0].Told = Work{Busy: true, Owes: true}
		s.Tasks, s.Owed = nil, nil
	})

	withdrawnRendering := with(renderingA(), func(s *State) {
		s.Now, s.LastEffect = 2100, 5
		s.Sessions[0].Told = Work{Quiet: true}
		s.Tasks, s.Owed, s.Pending = nil, nil, nil
	})
	begun := with(renderingA(), func(s *State) {
		s.Now = 2050
		s.Pending[0].Begun = true
	})
	withdrawnBegun := with(begun, func(s *State) {
		s.Now, s.LastEffect = 2100, 5
		s.Sessions[0].Told = Work{Busy: true}
		s.Tasks[0].Withdrawn = core.TaskWithdrawn
		s.Owed = nil
		s.Pending[0].Cancel = true
	})
	beganRendered := with(withdrawnBegun, func(s *State) {
		s.Now, s.LastEffect = 2200, 6
		s.Sessions[0].Told = Work{Quiet: true}
		s.Tasks, s.Pending = nil, nil
	})

	withdrawnAccepted := with(acceptedA(), func(s *State) {
		s.Now, s.LastEffect = 3000, 7
		s.Sessions[0].Told = Work{Busy: true}
		s.Tasks[0].Withdrawn = core.TaskWithdrawn
		s.Owed = nil
	})
	withdrawnRan := with(withdrawnAccepted, func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 3100, 11, 0
		a := &s.Sessions[0]
		a.Seen, a.Told, a.Entries = obs(1, 6), Work{Quiet: true}, []RoleEntry{{Role: "implementer", Given: 1, Served: 1}}
		s.Tasks = nil
	})
	withdrawnNoTurn := with(withdrawnAccepted, func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 2300+2*minute, 9, 0
		a := &s.Sessions[0]
		a.Told = Work{Quiet: true}
		s.Tasks = nil
	})

	nothingToSay := with(renderingA(), func(s *State) {
		s.Now, s.LastEffect = 2200, 5
		s.Sessions[0].Told = Work{Quiet: true}
		s.Tasks, s.Owed, s.Pending = nil, nil, nil
	})

	withdrawnRunning := with(runningA(), func(s *State) {
		s.Now = 3500
		s.Tasks[0].Withdrawn = core.TaskWithdrawn
	})
	withdrawnCut := with(withdrawnRunning, func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 4000, 10, 0
		a := &s.Sessions[0]
		a.Up, a.Activity, a.TurnBy, a.Told = false, ActivityUnknown, "", Work{Busy: true}
		a.EndToTell = "stopped" // the down names no cause: its launch ended, told as stopped
		s.Tasks = nil
	})

	// The requeue sites: each puts a withdrawn task back in the queue, which removes it instead.
	endedWithdrawn := with(withdrawnRunning, func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 4000, 10, 9000
		a := &s.Sessions[0]
		a.Seen, a.Activity, a.TurnBy, a.Told = obs(1, 7), ActivityIdle, "", Work{Busy: true}
		s.Tasks[0].Deadline = 9000
	})
	resultBoundRemoved := with(endedWithdrawn, func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 9000, 12, 0
		s.Sessions[0].Told = Work{Quiet: true}
		s.Tasks = nil
	})
	restartedWithdrawn := with(withdrawnAccepted, func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 3100, 9, 8100
		a := &s.Sessions[0]
		a.Activity, a.Asked, a.Seen = ActivityUnknown, 8, Obs{}
		u := &s.Tasks[0]
		u.Doubt, u.Deadline = true, 8100
		s.Pending = []Pending{{ID: 8, Kind: EffectAskState}}
	})
	doubtRemoved := with(restartedWithdrawn, func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 8100, 10, 0
		s.Tasks = nil
	})
	prepareBegun := with(preparingA(), func(s *State) {
		s.Now = 2250
		s.Pending[0].Begun = true
	})
	prepareWithdrawn := with(prepareBegun, func(s *State) {
		s.Now, s.LastEffect = 2260, 6
		s.Sessions[0].Told = Work{Busy: true}
		s.Tasks[0].Withdrawn = core.TaskWithdrawn
		s.Owed = nil
		s.Pending[0].Cancel = true
	})
	preparedRemoved := with(prepareWithdrawn, func(s *State) {
		s.Now, s.LastEffect = 2300, 7
		s.Sessions[0].Seen, s.Sessions[0].Told = obs(1, 2), Work{Quiet: true}
		s.Tasks, s.Pending = nil, nil
	})
	promptBegun := with(promptingA(), func(s *State) {
		s.Now = 2250
		s.Pending[0].Begun = true
	})
	promptWithdrawn := with(promptBegun, func(s *State) {
		s.Now, s.LastEffect = 2260, 6
		s.Sessions[0].Told = Work{Busy: true}
		s.Tasks[0].Withdrawn = core.TaskWithdrawn
		s.Owed = nil
		s.Pending[0].Cancel = true
	})
	refusedRemoved := with(promptWithdrawn, func(s *State) {
		s.Now, s.LastEffect = 2300, 7
		s.Sessions[0].Seen, s.Sessions[0].Told = obs(1, 5), Work{Quiet: true}
		s.Tasks, s.Pending = nil, nil
	})
	busyRemoved := with(promptWithdrawn, func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 2300, 8, hour
		a := &s.Sessions[0]
		a.Seen, a.Activity, a.Told = obs(1, 5), ActivityTurn, Work{Busy: true, Owes: true}
		s.Tasks, s.Pending = nil, nil
	})
	acceptedRemoved := with(withdrawnAccepted, func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 3100, 9, 0
		s.Sessions[0].Seen, s.Sessions[0].Told = obs(1, 6), Work{Quiet: true}
		s.Tasks = nil
	})
	busyLateRemoved := with(acceptedRemoved, func(s *State) {
		s.Alarm = hour
		s.Sessions[0].Activity, s.Sessions[0].Told = ActivityTurn, Work{Busy: true, Owes: true}
	})
	erroredRemoved := with(withdrawnRunning, func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 4000, 8, 3000+hour
		s.Sessions[0].Seen, s.Sessions[0].TurnBy = obs(1, 7), ""
		s.Tasks = nil
	})
	noTurn := PromptResult{Agent: agentA, Launch: 1, Obs: obs(1, 6), Task: taskA, Send: 1}
	refusedLate := func(code string) LateRefusal {
		return LateRefusal{Agent: agentA, Launch: 1, Obs: obs(1, 6), Task: taskA, Send: 1, Code: code}
	}
	withdrawAccepted := step{NewTaskWithdrawn(3000, agentA, taskA, phaseMoved), withdrawnAccepted, []Effect{
		mootDeliver(6, taskA, 1, core.TaskWithdrawn), work(7, agentA, Work{Busy: true})}}
	withdrawRunning := step{NewTaskWithdrawn(3500, agentA, taskA, phaseMoved), withdrawnRunning, nil}

	// twoCarried is taskB queued behind busyA's turn carrying two deliver records.
	twoCarried := with(busyA(), func(s *State) {
		s.Now, s.LastEffect, s.LastSeq, s.LastEpisode = 2000, 3, 2, 2
		s.Sessions[0].Told = Work{Busy: true, Owes: true, Queued: true}
		s.Tasks = []Task{taskAt(taskB, runA, 2, 2)}
		s.Owed = []Owed{owedDeliver("news:1", 1, taskB), owedDeliver(taskA, 2, taskB)}
	})

	// The shared-id case: agentA and agentB, each in a turn of its own, hold a queued task of one id.
	ownB := deliverSubject(agentB, taskA)
	sharedQueued := with(queuedBehindTurn(), func(s *State) {
		s.LastEffect, s.LastSeq, s.LastEpisode = 4, 2, 2
		b := idle(agentB, "tester", 1)
		b.Activity, b.Turn, b.TurnAt, b.LastStep = ActivityTurn, 1, 500, 500
		b.Entries, b.Told = []RoleEntry{{Role: "tester", Given: 1}}, Work{Busy: true, Owes: true, Queued: true}
		s.Sessions = append(s.Sessions, b)
		s.Tasks = append(s.Tasks, Task{ID: taskA, Agent: agentB, Seq: 2, Run: runA, Role: "tester", Entry: 1,
			Assignment: assignment(), Phase: TaskQueued})
		s.Owed = append(s.Owed, Owed{Kind: KindDeliver, Subject: ownB, Episode: 2, Carrier: ownB})
	})
	withdrawnOfB := with(sharedQueued, func(s *State) {
		s.Now, s.LastEffect = 2200, 6
		s.Sessions[1].Told = Work{Busy: true, Owes: true}
		s.Tasks, s.Owed = s.Tasks[:1], s.Owed[:1]
	})

	return []sequence{
		{
			name: "a withdrawal names its task's agent: one naming no agent changes nothing, and one naming agentB " +
				"leaves agentA's task of the same id owed",
			control: "task_withdrawn finds its task by id alone, so it withdraws agentA's task, the first of that id",
			start:   sharedQueued,
			steps: []step{
				{NewTaskWithdrawn(2100, "", taskA, phaseMoved), with(sharedQueued, func(s *State) { s.Now = 2100 }), nil},
				{NewTaskWithdrawn(2200, agentB, taskA, phaseMoved), withdrawnOfB, []Effect{
					{ID: 5, Kind: EffectMoot, Moot: core.Moot{Kind: KindDeliver, Subject: ownB, Episode: 2, By: core.TaskWithdrawn}},
					work(6, agentB, Work{Busy: true, Owes: true})}},
			},
		},
		{
			name:    "a withdrawal moots every deliver record its task carries",
			control: "a withdrawal moots only the first record its task carries",
			start:   twoCarried,
			steps: []step{
				{NewTaskWithdrawn(2100, agentA, taskB, phaseMoved), with(twoCarried, func(s *State) {
					s.Now, s.LastEffect = 2100, 6
					s.Sessions[0].Told = Work{Busy: true, Owes: true}
					s.Tasks, s.Owed = nil, nil
				}), []Effect{mootDeliver(4, "news:1", 1, core.TaskWithdrawn), mootDeliver(5, taskA, 2, core.TaskWithdrawn),
					work(6, agentA, Work{Busy: true, Owes: true})}},
			},
		},
		{
			name:    "a queued task withdrawn is removed and its wait mooted",
			control: "a withdrawn queued task stays, its wait open",
			start:   busyA(),
			steps: []step{
				{NewTaskReady(2000, readyA()), queuedBehindTurn(), queuedBehindTurnEffects()},
				{NewTaskWithdrawn(2100, agentA, taskA, phaseMoved), withdrawnQueued, []Effect{mootDeliver(3, taskA, 1, core.TaskWithdrawn),
					work(4, agentA, Work{Busy: true, Owes: true})}},
			},
		},
		{
			name:    "a task withdrawn while its render is not begun settles at once, and the render's late answer changes nothing",
			control: "a cancel before begin leaves the task rendering until the answer",
			start:   renderingA(),
			steps: []step{
				{NewTaskWithdrawn(2100, agentA, taskA, phaseMoved), withdrawnRendering, []Effect{mootDeliver(4, taskA, 1, core.TaskWithdrawn),
					work(5, agentA, Work{Quiet: true})}},
				{NewRendered(2200, Rendered{Effect: 2, Digest: "d1"}), with(withdrawnRendering, func(s *State) { s.Now = 2200 }), nil},
			},
		},
		{
			name:    "a task withdrawn after its render began waits for the render's answer, and then goes unsent",
			control: "a withdrawn task whose render answered is sent",
			start:   renderingA(),
			steps: []step{
				{NewBegin(2050, 2), begun, nil},
				{NewTaskWithdrawn(2100, agentA, taskA, phaseMoved), withdrawnBegun, []Effect{mootDeliver(4, taskA, 1, core.TaskWithdrawn),
					work(5, agentA, Work{Busy: true})}},
				{NewRendered(2200, Rendered{Effect: 2, Digest: "d1"}), beganRendered, []Effect{work(6, agentA, Work{Quiet: true})}},
			},
		},
		{
			name:    "a task withdrawn while accepted stays until its result, which ends it",
			control: "a withdrawn accepted task is removed at once, so its result is dropped and the record never told",
			start:   acceptedA(),
			steps: []step{
				{NewTaskWithdrawn(3000, agentA, taskA, phaseMoved), withdrawnAccepted, []Effect{mootDeliver(6, taskA, 1, core.TaskWithdrawn),
					work(7, agentA, Work{Busy: true})}},
				{NewPromptResult(3100, ran(1, obs(1, 6))), withdrawnRan, []Effect{started(8, agentA, taskA, 1),
					ended(9, agentA, taskA, 1, true, assignment()), work(10, agentA, Work{Quiet: true}), alarm(11, 0)}},
			},
		},
		{
			name:    "a withdrawn accepted task whose turn wait runs out is removed, not sent again, and charges nothing",
			control: "a withdrawn task back in the queue is sent again; or its missed turn is charged as a prompt failure",
			start:   acceptedA(),
			steps: []step{
				{NewTaskWithdrawn(3000, agentA, taskA, phaseMoved), withdrawnAccepted, []Effect{mootDeliver(6, taskA, 1, core.TaskWithdrawn),
					work(7, agentA, Work{Busy: true})}},
				{NewTick(2300 + 2*minute), withdrawnNoTurn, []Effect{work(8, agentA, Work{Quiet: true}), alarm(9, 0)}},
			},
		},
		{
			name:    "a task withdrawn with no reason given is withdrawn all the same, and its turn wait's end removes it",
			control: "the withdrawn mark is the producer's reason, so an empty reason marks nothing and the task is sent again",
			start:   acceptedA(),
			steps: []step{
				{NewTaskWithdrawn(3000, agentA, taskA, ""), withdrawnAccepted, []Effect{mootDeliver(6, taskA, 1, core.TaskWithdrawn),
					work(7, agentA, Work{Busy: true})}},
				{NewTick(2300 + 2*minute), withdrawnNoTurn, []Effect{work(8, agentA, Work{Quiet: true}), alarm(9, 0)}},
			},
		},
		{
			name:    "a render with nothing left to say withdraws the task and moots its wait",
			control: "a render with nothing to say is sent as an empty prompt",
			start:   renderingA(),
			steps: []step{
				{NewRendered(2200, Rendered{Effect: 2, Nothing: true}), nothingToSay, []Effect{
					mootDeliver(4, taskA, 1, core.NothingToTell), work(5, agentA, Work{Quiet: true})}},
			},
		},
		{
			name:    "a down removes a withdrawn running task rather than owing it again",
			control: "a down requeues a withdrawn task and opens a new episode for it",
			start:   runningA(),
			steps: []step{
				{NewTaskWithdrawn(3500, agentA, taskA, phaseMoved), withdrawnRunning, nil},
				{NewDown(4000, Down{Agent: agentA, Launch: 1, Cut: true}), withdrawnCut, []Effect{invalidate(8, agentA, taskA, 1),
					work(9, agentA, Work{Busy: true}), alarm(10, 0)}},
			},
		},
		{
			name:    "a withdrawn running task whose turn ended is removed at its result bound, not sent again",
			control: "expiry 7 keeps a withdrawn task in the queue",
			start:   runningA(),
			steps: []step{
				withdrawRunning,
				{NewTurnEnded(4000, turnOf(obs(1, 7))), endedWithdrawn, []Effect{progress(8, agentA), work(9, agentA, Work{Busy: true}),
					alarm(10, 9000)}},
				{NewTick(9000), resultBoundRemoved, []Effect{work(11, agentA, Work{Quiet: true}), alarm(12, 0)}},
			},
		},
		{
			name:    "a withdrawn accepted task in doubt after a restart is removed at the doubt's bound, not sent again",
			control: "expiry 8 keeps a withdrawn task in the queue",
			start:   acceptedA(),
			steps: []step{
				withdrawAccepted,
				{NewRestart(3100), restartedWithdrawn, []Effect{askState(8, agentA, 1), alarm(9, 8100)}},
				{NewTick(8100), doubtRemoved, []Effect{alarm(10, 0)}},
			},
		},
		{
			name:    "a withdrawn task whose start at the branch had begun is removed when the start answers, not sent",
			control: "prepared keeps a withdrawn task in the queue",
			start:   preparingA(),
			steps: []step{
				{NewBegin(2250, 4), prepareBegun, nil},
				{NewTaskWithdrawn(2260, agentA, taskA, phaseMoved), prepareWithdrawn, []Effect{mootDeliver(5, taskA, 1, core.TaskWithdrawn),
					work(6, agentA, Work{Busy: true})}},
				{NewPrepared(2300, Prepared{Effect: 4, Obs: obs(1, 2), Outcome: PrepareOK}), preparedRemoved,
					[]Effect{work(7, agentA, Work{Quiet: true})}},
			},
		},
		{
			name:    "a withdrawn task whose begun prompt is refused is removed and charges nothing",
			control: "a refused answer charges the prompt failure before it removes a withdrawn task",
			start:   promptingA(),
			steps: []step{
				{NewBegin(2250, 4), promptBegun, nil},
				{NewTaskWithdrawn(2260, agentA, taskA, phaseMoved), promptWithdrawn, []Effect{mootDeliver(5, taskA, 1, core.TaskWithdrawn),
					work(6, agentA, Work{Busy: true})}},
				{NewPromptAnswer(2300, PromptAnswer{Effect: 4, Obs: obs(1, 5), Outcome: AnswerRefused}), refusedRemoved,
					[]Effect{work(7, agentA, Work{Quiet: true})}},
			},
		},
		{
			name:    "a withdrawn task whose begun prompt is answered busy is removed",
			control: "a busy answer keeps a withdrawn task in the queue",
			start:   promptingA(),
			steps: []step{
				{NewBegin(2250, 4), promptBegun, nil},
				{NewTaskWithdrawn(2260, agentA, taskA, phaseMoved), promptWithdrawn, []Effect{mootDeliver(5, taskA, 1, core.TaskWithdrawn),
					work(6, agentA, Work{Busy: true})}},
				{NewPromptAnswer(2300, PromptAnswer{Effect: 4, Obs: obs(1, 5), Outcome: AnswerBusy}), busyRemoved,
					[]Effect{work(7, agentA, Work{Busy: true, Owes: true}), alarm(8, hour)}},
			},
		},
		{
			name:    "a withdrawn accepted task whose result says no turn ran is removed and charges nothing",
			control: "a no-turn result charges the prompt failure before it removes a withdrawn task",
			start:   acceptedA(),
			steps: []step{
				withdrawAccepted,
				{NewPromptResult(3100, noTurn), acceptedRemoved, []Effect{work(8, agentA, Work{Quiet: true}), alarm(9, 0)}},
			},
		},
		{
			name:    "a withdrawn running task whose result is a provider error is removed, not retried",
			control: "a provider-error result keeps a withdrawn task in the queue for its retry",
			start:   runningA(),
			steps: []step{
				withdrawRunning,
				{NewPromptResult(4000, overloaded(1, 1, obs(1, 7))), erroredRemoved, []Effect{alarm(8, 3000+hour)}},
			},
		},
		{
			name:    "a withdrawn accepted task refused late is removed and charges nothing",
			control: "a late refusal charges the prompt failure before it removes a withdrawn task",
			start:   acceptedA(),
			steps: []step{
				withdrawAccepted,
				{NewLateRefusal(3100, refusedLate("invalid_request")), acceptedRemoved, []Effect{work(8, agentA, Work{Quiet: true}),
					alarm(9, 0)}},
			},
		},
		{
			name:    "a withdrawn accepted task refused late as busy is removed",
			control: "a busy late refusal keeps a withdrawn task in the queue",
			start:   acceptedA(),
			steps: []step{
				withdrawAccepted,
				{NewLateRefusal(3100, refusedLate("session_busy")), busyLateRemoved, []Effect{
					work(8, agentA, Work{Busy: true, Owes: true}), alarm(9, hour)}},
			},
		},
	}
}
