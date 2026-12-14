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

func mootDeliver(id core.EffectID, subject string, episode int64, by string) Effect {
	return Effect{ID: id, Kind: EffectMoot, Moot: core.Moot{Kind: KindDeliver, Subject: subject, Episode: episode, By: by}}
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
		s.Owed = []Owed{{Kind: KindDeliver, Subject: taskA, Episode: 1, Carrier: taskA}}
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
		s.Tasks[0].Withdrawn = phaseMoved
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
		s.Tasks[0].Withdrawn = phaseMoved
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
		s.Tasks[0].Withdrawn = phaseMoved
	})
	withdrawnCut := with(withdrawnRunning, func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 4000, 10, 0
		a := &s.Sessions[0]
		a.Up, a.Activity, a.TurnBy, a.Told = false, ActivityUnknown, "", Work{Busy: true}
		s.Tasks = nil
	})

	// twoCarried is taskB queued behind busyA's turn carrying two deliver records.
	twoCarried := with(busyA(), func(s *State) {
		s.Now, s.LastEffect, s.LastSeq, s.LastEpisode = 2000, 3, 2, 2
		s.Sessions[0].Told = Work{Busy: true, Owes: true, Queued: true}
		s.Tasks = []Task{taskAt(taskB, runA, 2, 2)}
		s.Owed = []Owed{{Kind: KindDeliver, Subject: "news:1", Episode: 1, Carrier: taskB},
			{Kind: KindDeliver, Subject: taskA, Episode: 2, Carrier: taskB}}
	})

	return []sequence{
		{
			name:    "a withdrawal moots every deliver record its task carries",
			control: "a withdrawal moots only the first record its task carries",
			start:   twoCarried,
			steps: []step{
				{NewTaskWithdrawn(2100, taskB, phaseMoved), with(twoCarried, func(s *State) {
					s.Now, s.LastEffect = 2100, 6
					s.Sessions[0].Told = Work{Busy: true, Owes: true}
					s.Tasks, s.Owed = nil, nil
				}), []Effect{mootDeliver(4, "news:1", 1, phaseMoved), mootDeliver(5, taskA, 2, phaseMoved),
					work(6, agentA, Work{Busy: true, Owes: true})}},
			},
		},
		{
			name:    "a queued task withdrawn is removed and its wait mooted",
			control: "a withdrawn queued task stays, its wait open",
			start:   busyA(),
			steps: []step{
				{NewTaskReady(2000, readyA()), queuedBehindTurn(), queuedBehindTurnEffects()},
				{NewTaskWithdrawn(2100, taskA, phaseMoved), withdrawnQueued, []Effect{mootDeliver(3, taskA, 1, phaseMoved),
					work(4, agentA, Work{Busy: true, Owes: true})}},
			},
		},
		{
			name:    "a task withdrawn while its render is not begun settles at once, and the render's late answer changes nothing",
			control: "a cancel before begin leaves the task rendering until the answer",
			start:   renderingA(),
			steps: []step{
				{NewTaskWithdrawn(2100, taskA, phaseMoved), withdrawnRendering, []Effect{mootDeliver(4, taskA, 1, phaseMoved),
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
				{NewTaskWithdrawn(2100, taskA, phaseMoved), withdrawnBegun, []Effect{mootDeliver(4, taskA, 1, phaseMoved),
					work(5, agentA, Work{Busy: true})}},
				{NewRendered(2200, Rendered{Effect: 2, Digest: "d1"}), beganRendered, []Effect{work(6, agentA, Work{Quiet: true})}},
			},
		},
		{
			name:    "a task withdrawn while accepted stays until its result, which ends it",
			control: "a withdrawn accepted task is removed at once, so its result is dropped and the record never told",
			start:   acceptedA(),
			steps: []step{
				{NewTaskWithdrawn(3000, taskA, phaseMoved), withdrawnAccepted, []Effect{mootDeliver(6, taskA, 1, phaseMoved),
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
				{NewTaskWithdrawn(3000, taskA, phaseMoved), withdrawnAccepted, []Effect{mootDeliver(6, taskA, 1, phaseMoved),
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
					mootDeliver(4, taskA, 1, "nothing left to say"), work(5, agentA, Work{Quiet: true})}},
			},
		},
		{
			name:    "a down removes a withdrawn running task rather than owing it again",
			control: "a down requeues a withdrawn task and opens a new episode for it",
			start:   runningA(),
			steps: []step{
				{NewTaskWithdrawn(3500, taskA, phaseMoved), withdrawnRunning, nil},
				{NewDown(4000, Down{Agent: agentA, Launch: 1, Cut: true}), withdrawnCut, []Effect{invalidate(8, agentA, taskA, 1),
					work(9, agentA, Work{Busy: true}), alarm(10, 0)}},
			},
		},
	}
}
