package delivery

import "github.com/sjawhar/legion/daemon/internal/core"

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
	// retrying is noticeA to agentA waiting out the publish retry after its attempt 1 found no holder.
	retrying := with(State{Now: 1000, LastEffect: 3, LastSeq: 1, LastEpisode: 1, Alarm: 31_000,
		Sessions: []Session{idle(agentA, "implementer", 1)}}, func(s *State) {
		n := noticeTo(noticeA, agentA)
		n.Route, n.Attempts, n.RetryAt = agentA, 1, 31_000
		s.Notices = []Notice{n}
		s.Owed = []Owed{{Kind: KindNotice, Subject: core.DeliveryNoticeSubject(agentA, noticeA), Episode: 1}}
	})
	publishedAtPoint := with(retrying, func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 2000, 5, 0
		n := &s.Notices[0]
		n.RetryAt, n.Phase, n.Attempts, n.Attempt = 0, NoticePublishing, 2, Attempt{N: 2, Recipient: agentA, Launch: 1, Effect: 4}
		s.Pending = []Pending{{ID: 4, Kind: EffectPublish}}
	})
	return []sequence{
		{
			name:    "at its work point a notice waiting out a failed publish goes at once, with no close or moot",
			control: "a notice's work point leaves its retry wait standing",
			start:   retrying,
			steps: []step{
				{NewWorkPoint(2000, KindNotice, core.DeliveryNoticeSubject(agentA, noticeA), 1), publishedAtPoint,
					[]Effect{publish(4, noticeA, 2, agentA, 1), alarm(5, 0)}},
			},
		},
		{
			name:    "at its work point an accepted task that never started is sent again under the same id and invocation, with no close or moot",
			control: "the work point changes nothing, so a silent accepted task waits out its whole turn wait",
			start:   acceptedA(),
			steps: []step{
				{NewWorkPoint(3000, KindDeliver, deliverSubject(agentA, taskA), 1), resentAtPoint, []Effect{promptA(6, 1, 1, 2, "d1")}},
			},
		},
		{
			name:    "a work point of a stale episode changes nothing",
			control: "a work point is matched by kind and subject alone",
			start:   acceptedA(),
			steps: []step{
				{NewWorkPoint(3000, KindDeliver, deliverSubject(agentA, taskA), 2), with(acceptedA(), func(s *State) { s.Now = 3000 }), nil},
			},
		},
		{
			name:    "a work point of a queued task changes nothing",
			control: "a work point that finds its carrier still queued ends the obligation, as a moot",
			start:   queuedBehindTurn(),
			steps: []step{
				{NewWorkPoint(3000, KindDeliver, deliverSubject(agentA, taskA), 1), with(queuedBehindTurn(), func(s *State) { s.Now = 3000 }), nil},
			},
		},
		{
			name:    "a work point of a task whose render or prompt is in flight changes nothing",
			control: "a work point requeues its carrier in any phase, so a second render or prompt goes out while the first is in flight",
			start:   renderingA(),
			steps: []step{
				{NewWorkPoint(2100, KindDeliver, deliverSubject(agentA, taskA), 1), with(renderingA(), func(s *State) { s.Now = 2100 }), nil},
				{NewRendered(2200, Rendered{Effect: 2, Digest: "d1"}), promptingA(), []Effect{promptA(4, 1, 1, 1, "d1")}},
				{NewWorkPoint(2250, KindDeliver, deliverSubject(agentA, taskA), 1), with(promptingA(), func(s *State) { s.Now = 2250 }), nil},
			},
		},
	}
}
