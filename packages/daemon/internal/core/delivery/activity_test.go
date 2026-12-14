package delivery

import "github.com/sjawhar/legion/daemon/internal/core"

func dropReplaces(step stepper) stepper {
	return func(l Limits, s State, e Event) (State, []Effect) {
		next, effects := step(l, s, e)
		var kept []Effect
		for _, eff := range effects {
			if eff.Kind != EffectReplace {
				kept = append(kept, eff)
			}
		}
		return next, kept
	}
}

func compact(id core.EffectID, agent string, launch int64, request string) Effect {
	return Effect{ID: id, Kind: EffectCompact, Compact: Compact{Agent: agent, Launch: launch, Request: request}}
}

func activity() []sequence {
	// The compaction case: taskA waits out its provider-error ladder on an idle agent.
	laddered := with(idleA(), func(s *State) {
		s.LastEffect, s.LastSeq, s.LastEpisode, s.Alarm = 9, 1, 2, 40_000
		s.Sessions[0].Told = Work{Owes: true, Quiet: true}
		u := queuedA()
		u.Sends, u.Closed, u.Started, u.ProviderErrors, u.SendAt, u.Note = 1, 1, true, 1, 40_000, "overloaded:529"
		s.Tasks = []Task{u}
		s.Owed = []Owed{{Kind: KindDeliver, Subject: taskA, Episode: 2, Carrier: taskA}}
	})
	compacting := with(laddered, func(s *State) {
		s.Now, s.LastEffect = 2000, 11
		a := &s.Sessions[0]
		a.Activity, a.Compact, a.Told = ActivityCompacting, 10, Work{Busy: true, Owes: true}
		s.Pending = []Pending{{ID: 10, Kind: EffectCompact}}
	})
	compacted := with(compacting, func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 3000, 13, 0
		a := &s.Sessions[0]
		a.Activity, a.Compact = ActivityIdle, 0
		u := &s.Tasks[0]
		u.SendAt, u.ProviderErrors, u.Phase, u.Effect, u.Inv = 0, 0, TaskRendering, 12, Invocation{ID: 2, LastSend: 1, Launch: 1}
		s.Pending = []Pending{{ID: 12, Kind: EffectRender}}
	})

	// The stall case: busyA's turn shows no step for the implementer's bound.
	stalled := with(busyA(), func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 500+hour, 2, 500+2*hour
		s.Sessions[0].LastStep = 500 + hour
	})
	frozenFacts := readyFacts("implementer", 1)
	frozenFacts.Sendable, frozenFacts.Frozen = false, true
	frozen := with(stalled, func(s *State) {
		s.Now = 600 + hour
		s.Sessions[0].Facts = frozenFacts
	})

	// The controller case: the controller in a turn since 500.
	inTurn := controller()
	inTurn.Activity, inTurn.Turn, inTurn.TurnAt, inTurn.LastStep, inTurn.Told = ActivityTurn, 1, 500, 500, Work{Busy: true, Owes: true}
	controllerStart := State{Now: 1000, Alarm: 500 + 90*minute, Sessions: []Session{inTurn}}
	pastBound := with(controllerStart, func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 500+90*minute, 2, 500+180*minute
		s.Sessions[0].TurnAt = 500 + 90*minute
	})

	background := with(idleA(), func(s *State) {
		s.Now, s.LastEffect = 2000, 1
		s.Sessions[0].Background, s.Sessions[0].Told = true, Work{}
	})

	return []sequence{
		{
			name:    "a compaction asked of an idle agent runs, and its good end sends a task waiting out its provider-error ladder at once",
			control: "a good compaction leaves queued tasks waiting out their provider-error ladder",
			start:   laddered,
			steps: []step{
				{NewCompactAsked(2000, CompactAsked{Agent: agentA, Request: "handoff-1", By: owner}), compacting, []Effect{
					compact(10, agentA, 1, "handoff-1"), work(11, agentA, Work{Busy: true, Owes: true})}},
				{NewCompactEnded(3000, 10, true), compacted, []Effect{render(12, agentA, taskA, 2), alarm(13, 0)}},
			},
		},
		{
			name:    "a turn that shows no step for its role's bound asks for the session's replacement once a bound, and not while frozen",
			control: "the stall bound is not acted on; or it is acted on while the agent is frozen",
			start:   busyA(),
			steps: []step{
				{NewTick(500 + hour), stalled, []Effect{replace(1, agentA, 1, "its turn showed no step"), alarm(2, 500+2*hour)}},
				{NewFacts(600+hour, agentA, frozenFacts), frozen, nil},
				{NewTick(500 + 2*hour), with(frozen, func(s *State) { s.Now, s.LastEffect, s.Alarm = 500+2*hour, 3, 0 }), []Effect{alarm(3, 0)}},
			},
		},
		{
			name:    "a controller turn open past its bound asks for the controller's replacement",
			control: "the controller's turn bound is not acted on",
			start:   controllerStart,
			steps: []step{
				{NewTick(500 + 90*minute), pastBound, []Effect{replace(1, ctl, 1, "its turn stayed open past its bound"), alarm(2, 500+180*minute)}},
			},
		},
		{
			name:    "an agent that reports background work is not quiet until it reports none",
			control: "a background report is not read, so an agent with background work reads as quiet",
			start:   idleA(),
			steps: []step{
				{NewActivityReported(2000, Background{Agent: agentA, Launch: 1, Running: true}), background, []Effect{work(1, agentA, Work{})}},
				{NewActivityReported(3000, Background{Agent: agentA, Launch: 1}), with(background, func(s *State) {
					s.Now, s.LastEffect = 3000, 2
					s.Sessions[0].Background, s.Sessions[0].Told = false, Work{Quiet: true}
				}), []Effect{work(2, agentA, Work{Quiet: true})}},
			},
		},
	}
}
