package delivery

func workPointIgnored(step stepper) stepper {
	return func(l Limits, s State, e Event) (State, []Effect) {
		if e.Kind == EventWorkPoint {
			e = NewTick(e.At)
		}
		return step(l, s, e)
	}
}

func workPoints() []sequence {
	resentAtPoint := with(acceptedA(), func(s *State) {
		s.Now, s.LastEffect = 3000, 6
		u := &s.Tasks[0]
		u.Phase, u.Sends, u.Effect, u.Inv.LastSend = TaskPrompting, 2, 6, 2
		s.Pending = []Pending{{ID: 6, Kind: EffectPrompt}}
	})
	return []sequence{
		{
			name:    "at its work point an accepted task that never started is sent again under the same id and invocation, with no close or moot",
			control: "the work point changes nothing, so a silent accepted task waits out its whole turn wait",
			start:   acceptedA(),
			steps: []step{
				{NewWorkPoint(3000, KindDeliver, taskA, 1), resentAtPoint, []Effect{promptA(6, 1, 1, 2, "d1")}},
			},
		},
		{
			name:    "a work point of a stale episode changes nothing",
			control: "a work point is matched by kind and subject alone",
			start:   acceptedA(),
			steps: []step{
				{NewWorkPoint(3000, KindDeliver, taskA, 2), with(acceptedA(), func(s *State) { s.Now = 3000 }), nil},
			},
		},
		{
			name:    "a work point of a queued task changes nothing",
			control: "a work point requeues its carrier in any phase",
			start:   queuedBehindTurn(),
			steps: []step{
				{NewWorkPoint(3000, KindDeliver, taskA, 1), with(queuedBehindTurn(), func(s *State) { s.Now = 3000 }), nil},
			},
		},
	}
}
