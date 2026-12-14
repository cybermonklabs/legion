package delivery

import "github.com/sjawhar/legion/daemon/internal/core"

func dropNeeds(step stepper) stepper {
	return func(l Limits, s State, e Event) (State, []Effect) {
		next, effects := step(l, s, e)
		var kept []Effect
		for _, eff := range effects {
			if eff.Kind != EffectNeed {
				kept = append(kept, eff)
			}
		}
		return next, kept
	}
}

const noticeA = "outbox:9"

func publish(id core.EffectID, notice string, attempt int64, recipient string, launch int64) Effect {
	return Effect{ID: id, Kind: EffectPublish, Publish: Publish{Notice: notice, Attempt: attempt, Recipient: recipient, Launch: launch}}
}

func need(id core.EffectID, agent, ref string) Effect {
	return Effect{ID: id, Kind: EffectNeed, Need: Need{Agent: agent, Ref: ref}}
}

func noNeed(id core.EffectID, agent, ref string) Effect {
	return Effect{ID: id, Kind: EffectNoNeed, Need: Need{Agent: agent, Ref: ref}}
}

func openNotice(id core.EffectID, subject string, episode int64, to string) Effect {
	return Effect{ID: id, Kind: EffectOpen, Open: core.Open{Kind: KindNotice, Subject: subject, Episode: episode, Owner: to, WorkLimit: core.NoticeBound}}
}

func carried(id core.EffectID, notice, agent string, launch int64) Effect {
	return Effect{ID: id, Kind: EffectNoticeCarried, NoticeCarried: NoticeCarried{Notice: notice, Agent: agent, Launch: launch}}
}

func architect() Session {
	return idle(owner, "architect", 1)
}

func controller() Session {
	c := idle(ctl, "controller", 1)
	c.Facts.Controller, c.Facts.Owner, c.Facts.Owners = true, "operator", nil
	return c
}

// noticeTo is notice n to to as notice_ready adds it, the first entry of the state's sequence.
func noticeTo(n, to string) Notice {
	return Notice{ID: n, To: to, Issue: "LEG-7", Seq: 1, Phase: NoticeWaiting}
}

func readyNotice(n, to string) NoticeReady {
	return NoticeReady{Notice: n, To: to, Issue: "LEG-7"}
}

// publishedTo is a state of agent sessions and notice noticeA to agentA, its attempt 1 published
// to recipient's launch 1 in phase, by effect 5 when it is publishing.
func publishedTo(sessions []Session, recipient string, phase NoticePhase) State {
	n := noticeTo(noticeA, agentA)
	n.Route, n.Phase, n.Attempts = recipient, phase, 1
	n.Attempt = Attempt{N: 1, Recipient: recipient, Launch: 1}
	s := State{Now: 1500, LastEffect: 5, LastSeq: 1, LastEpisode: 1, Sessions: sessions, Notices: []Notice{n},
		Owed: []Owed{{Kind: KindNotice, Subject: noticeA, Episode: 1}}}
	if phase == NoticePublishing {
		s.Notices[0].Attempt.Effect = 5
		s.Pending = []Pending{{ID: 5, Kind: EffectPublish, Begun: true}}
	} else {
		s.Notices[0].Attempt.AcceptedAt = 1500
	}
	return s
}

func notices() []sequence {
	// The block case: agentA is in backlog; its architect and the controller are ready.
	backlogged := idle(agentA, "implementer", 1)
	backlogged.Facts.Sendable, backlogged.Facts.Recipient, backlogged.Facts.Blocked = false, false, "backlog"
	blockedStart := State{Now: 1000, Sessions: []Session{architect(), backlogged, controller()}}
	toController := with(blockedStart, func(s *State) {
		s.Now, s.LastEffect, s.LastSeq, s.LastEpisode = 2000, 2, 1, 1
		n := noticeTo(noticeA, agentA)
		n.Route, n.Phase, n.Attempts, n.Attempt = ctl, NoticePublishing, 1, Attempt{N: 1, Recipient: ctl, Launch: 1, Effect: 2}
		s.Notices = []Notice{n}
		s.Owed = []Owed{{Kind: KindNotice, Subject: noticeA, Episode: 1}}
		s.Pending = []Pending{{ID: 2, Kind: EffectPublish}}
	})

	// The need case: agentA's session is booting: a recipient, not ready.
	bootingA := Session{Agent: agentA, Known: true, Activity: ActivityUnknown, Told: Work{Busy: true},
		Facts: Facts{Launch: 1, Recipient: true, Owner: owner, Owners: []string{owner}, Role: "implementer"}}
	bootStart := State{Now: 1000, Sessions: []Session{bootingA}}
	needed := with(bootStart, func(s *State) {
		s.Now, s.LastEffect, s.LastSeq, s.LastEpisode = 2000, 2, 1, 1
		s.Sessions[0].Needs = []string{noticeA}
		n := noticeTo(noticeA, agentA)
		n.Route = agentA
		s.Notices = []Notice{n}
		s.Owed = []Owed{{Kind: KindNotice, Subject: noticeA, Episode: 1}}
	})
	upA := with(needed, func(s *State) {
		s.Now, s.LastEffect = 4000, 3
		a := &s.Sessions[0]
		a.Launch, a.Up, a.Activity, a.Told = 1, true, ActivityIdle, Work{Quiet: true}
	})
	publishingA := with(upA, func(s *State) {
		s.LastEffect = 4
		s.Sessions[0].Facts = readyFacts("implementer", 1)
		n := &s.Notices[0]
		n.Phase, n.Attempts, n.Attempt = NoticePublishing, 1, Attempt{N: 1, Recipient: agentA, Launch: 1, Effect: 4}
		s.Pending = []Pending{{ID: 4, Kind: EffectPublish}}
	})
	acceptedNotice := with(publishingA, func(s *State) {
		s.Now = 4100
		n := &s.Notices[0]
		n.Phase, n.Attempt.Effect, n.Attempt.AcceptedAt = NoticeAccepted, 0, 4100
		s.Pending = nil
	})
	carriedA := with(acceptedNotice, func(s *State) {
		s.Now, s.LastEffect = 4300, 7
		s.Sessions[0].Needs = nil
		s.Notices, s.Owed = nil, nil
	})
	withdrawnWaiting := with(needed, func(s *State) {
		s.Now, s.LastEffect = 2100, 4
		s.Sessions[0].Needs = nil
		s.Notices, s.Owed = nil, nil
	})
	withdrawnAccepted := with(acceptedNotice, func(s *State) {
		s.Now, s.LastEffect = 4200, 6
		s.Sessions[0].Needs = nil
		s.Notices, s.Owed = nil, nil
	})

	// The reroute case: a publish to agentA, begun, when agentA stops being a recipient.
	failedA := readyFacts("implementer", 1)
	failedA.Sendable, failedA.Recipient = false, false
	rerouteStart := publishedTo([]Session{architect(), idle(agentA, "implementer", 1)}, agentA, NoticePublishing)
	cancelAsked := with(rerouteStart, func(s *State) {
		s.Now = 2000
		s.Sessions[1].Facts = failedA
		s.Pending[0].Cancel = true
	})
	rerouted := with(cancelAsked, func(s *State) {
		s.Now, s.LastEffect = 2100, 6
		n := &s.Notices[0]
		n.Route, n.Attempts, n.Attempt = owner, 2, Attempt{N: 2, Recipient: owner, Launch: 1, Effect: 6}
		s.Pending = []Pending{{ID: 6, Kind: EffectPublish}}
	})

	// The death case: agentA's launch 1 ends after it accepted the notice.
	deathStart := publishedTo([]Session{idle(agentA, "implementer", 1)}, agentA, NoticeAccepted)
	voided := with(deathStart, func(s *State) {
		s.Now, s.LastEffect = 2000, 7
		a := &s.Sessions[0]
		a.Up, a.Activity, a.Needs, a.Told = false, ActivityUnknown, []string{noticeA}, Work{Busy: true}
		n := &s.Notices[0]
		n.Phase, n.Attempt = NoticeWaiting, Attempt{}
	})
	up2 := with(voided, func(s *State) {
		s.Now, s.LastEffect = 3000, 8
		a := &s.Sessions[0]
		a.Launch, a.Up, a.Activity, a.Told = 2, true, ActivityIdle, Work{Quiet: true}
	})
	republished := with(up2, func(s *State) {
		s.LastEffect = 9
		s.Sessions[0].Facts = readyFacts("implementer", 2)
		n := &s.Notices[0]
		n.Phase, n.Attempts, n.Attempt = NoticePublishing, 2, Attempt{N: 2, Recipient: agentA, Launch: 2, Effect: 9}
		s.Pending = []Pending{{ID: 9, Kind: EffectPublish}}
	})

	// The episode case: the composed step's telling notice of episode 2 to the architect.
	const told2 = "ob:deliver:2"
	telling := NoticeReady{Notice: told2, To: owner, Issue: "LEG-7", Cause: "overdue", Telling: true}
	tellingStart := State{Now: 1000, Sessions: []Session{architect()}}
	tellingPublishing := with(tellingStart, func(s *State) {
		s.Now, s.LastEffect, s.LastSeq = 2000, 1, 1
		n := noticeTo(told2, owner)
		n.Telling, n.Cause, n.Route, n.Phase, n.Attempts = true, "overdue", owner, NoticePublishing, 1
		n.Attempt = Attempt{N: 1, Recipient: owner, Launch: 1, Effect: 1}
		s.Notices = []Notice{n}
		s.Pending = []Pending{{ID: 1, Kind: EffectPublish}}
	})
	tellingAccepted := with(tellingPublishing, func(s *State) {
		s.Now = 2100
		n := &s.Notices[0]
		n.Phase, n.Attempt.Effect, n.Attempt.AcceptedAt = NoticeAccepted, 0, 2100
		s.Pending = nil
	})
	tellingPublish := publish(1, told2, 1, owner, 1)
	tellingPublish.Publish.Telling, tellingPublish.Publish.Cause = true, "overdue"

	// The refused-start case: the architect is ready beside agentA.
	refusedStart := with(preparingA(), func(s *State) { s.Sessions = append([]Session{architect()}, s.Sessions...) })
	const refusedNotice = "refused:" + taskA + ":1"
	const refusedCause = "the working copy holds work; its start at the branch was refused"
	refused := with(refusedStart, func(s *State) {
		s.Now, s.LastEffect, s.LastSeq, s.LastEpisode, s.Alarm = 2300, 8, 2, 2, 2300+30_000
		a := &s.Sessions[1]
		a.Seen, a.Told = obs(1, 2), Work{Owes: true, Quiet: true}
		u := &s.Tasks[0]
		u.Phase, u.Effect, u.SendAt = TaskQueued, 0, 2300+30_000
		s.Notices = []Notice{{ID: refusedNotice, To: owner, Seq: 2, Route: owner, Phase: NoticePublishing, Attempts: 1,
			Attempt: Attempt{N: 1, Recipient: owner, Launch: 1, Effect: 6}, Cause: refusedCause}}
		s.Owed = []Owed{{Kind: KindDeliver, Subject: taskA, Episode: 1, Carrier: taskA}, {Kind: KindNotice, Subject: refusedNotice, Episode: 2}}
		s.Pending = []Pending{{ID: 6, Kind: EffectPublish}}
	})
	reprepare := with(refused, func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 2300+30_000, 11, 0
		s.Sessions[1].Told = Work{Busy: true, Owes: true}
		u := &s.Tasks[0]
		u.Phase, u.Effect = TaskPreparing, 9
		s.Pending = append(s.Pending, Pending{ID: 9, Kind: EffectPrepare})
	})
	refusedAgain := with(reprepare, func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 2400+30_000, 13, 2400+60_000
		s.Sessions[1].Seen, s.Sessions[1].Told = obs(1, 3), Work{Owes: true, Quiet: true}
		u := &s.Tasks[0]
		u.Phase, u.Effect, u.SendAt = TaskQueued, 0, 2400+60_000
		s.Pending = s.Pending[:1]
	})
	refusedPublish := publish(6, refusedNotice, 1, owner, 1)
	refusedPublish.Publish.Cause = refusedCause

	return []sequence{
		{
			name:    "a notice to a blocked recipient goes to the controller even when its architect is eligible",
			control: "routing walks the recipient's owners before it reads the block, so the architect gets the notice",
			start:   blockedStart,
			steps: []step{
				{NewNoticeReady(2000, readyNotice(noticeA, agentA)), toController, []Effect{openNotice(1, noticeA, 1, agentA),
					publish(2, noticeA, 1, ctl, 1)}},
			},
		},
		{
			name: "a notice waiting for a booting agent asks for it once and the step settles; only the report of that " +
				"attempt in that launch carries it",
			control: "need is sent at every round while the agent is not reachable; or a report of another launch carries the notice",
			start:   bootStart,
			steps: []step{
				{NewNoticeReady(2000, readyNotice(noticeA, agentA)), needed, []Effect{openNotice(1, noticeA, 1, agentA), need(2, agentA, noticeA)}},
				{NewTick(3000), with(needed, func(s *State) { s.Now = 3000 }), nil},
				{NewUp(4000, Up{Agent: agentA, Launch: 1}), upA, []Effect{work(3, agentA, Work{Quiet: true})}},
				{NewFacts(4000, agentA, readyFacts("implementer", 1)), publishingA, []Effect{publish(4, noticeA, 1, agentA, 1)}},
				{NewPublished(4100, 4, PublishAccepted), acceptedNotice, nil},
				{NewNoticeShown(4200, NoticeShown{Agent: agentA, Launch: 2, Notice: noticeA, Attempt: 1}),
					with(acceptedNotice, func(s *State) { s.Now = 4200 }), nil},
				{NewNoticeShown(4300, NoticeShown{Agent: agentA, Launch: 1, Notice: noticeA, Attempt: 1}), carriedA, []Effect{
					noNeed(5, agentA, noticeA),
					{ID: 6, Kind: EffectClose, Close: core.Close{Kind: KindNotice, Subject: noticeA, Episode: 1, Outcome: "carried"}},
					carried(7, noticeA, agentA, 1)}},
			},
		},
		{
			name:    "a withdrawn waiting notice is removed, its need taken back and its wait mooted",
			control: "a withdrawn notice stays, its wait open",
			start:   bootStart,
			steps: []step{
				{NewNoticeReady(2000, readyNotice(noticeA, agentA)), needed, []Effect{openNotice(1, noticeA, 1, agentA), need(2, agentA, noticeA)}},
				{NewNoticeWithdrawn(2100, noticeA, "superseded"), withdrawnWaiting, []Effect{noNeed(3, agentA, noticeA),
					{ID: 4, Kind: EffectMoot, Moot: core.Moot{Kind: KindNotice, Subject: noticeA, Episode: 1, By: "superseded"}}}},
			},
		},
		{
			name:    "a withdrawn accepted notice is removed, so a later report of its attempt carries nothing",
			control: "a withdrawn accepted notice stays, and its report closes a wait already mooted",
			start:   acceptedNotice,
			steps: []step{
				{NewNoticeWithdrawn(4200, noticeA, "superseded"), withdrawnAccepted, []Effect{noNeed(5, agentA, noticeA),
					{ID: 6, Kind: EffectMoot, Moot: core.Moot{Kind: KindNotice, Subject: noticeA, Episode: 1, By: "superseded"}}}},
				{NewNoticeShown(4300, NoticeShown{Agent: agentA, Launch: 1, Notice: noticeA, Attempt: 1}),
					with(withdrawnAccepted, func(s *State) { s.Now = 4300 }), nil},
			},
		},
		{
			name: "a begun publish to a recipient that stopped being one waits for its answer, and its acceptance is voided " +
				"and goes to the new route",
			control: "an accepted attempt whose recipient stopped being one stands, so the notice is never carried",
			start:   rerouteStart,
			steps: []step{
				{NewFacts(2000, agentA, failedA), cancelAsked, nil},
				{NewPublished(2100, 5, PublishAccepted), rerouted, []Effect{publish(6, noticeA, 2, owner, 1)}},
			},
		},
		{
			name:    "a recipient whose launch ends after it accepted the notice is asked for again and gets it on its next launch",
			control: "a down leaves the attempt it ended accepted, so the notice waits for a turn of a dead launch",
			start:   deathStart,
			steps: []step{
				{NewDown(2000, Down{Agent: agentA, Launch: 1, Cut: true}), voided, []Effect{need(6, agentA, noticeA), work(7, agentA, Work{Busy: true})}},
				{NewUp(3000, Up{Agent: agentA, Launch: 2}), up2, []Effect{work(8, agentA, Work{Quiet: true})}},
				{NewFacts(3000, agentA, readyFacts("implementer", 2)), republished, []Effect{publish(9, noticeA, 2, agentA, 2)}},
			},
		},
		{
			name: "a telling notice opens no wait, a report of an earlier episode's notice carries nothing of it, and its " +
				"own report is told to the composed step",
			control: "a report is matched to a notice by attempt and recipient alone, so the earlier episode's report carries the later notice",
			start:   tellingStart,
			steps: []step{
				{NewNoticeReady(2000, telling), tellingPublishing, []Effect{tellingPublish}},
				{NewPublished(2100, 1, PublishAccepted), tellingAccepted, nil},
				{NewNoticeShown(2200, NoticeShown{Agent: owner, Launch: 1, Notice: "ob:deliver:1", Attempt: 1}),
					with(tellingAccepted, func(s *State) { s.Now = 2200 }), nil},
				{NewNoticeShown(2300, NoticeShown{Agent: owner, Launch: 1, Notice: told2, Attempt: 1}),
					with(tellingAccepted, func(s *State) { s.Now, s.LastEffect, s.Notices = 2300, 2, nil }),
					[]Effect{carried(2, told2, owner, 1)}},
			},
		},
		{
			name:    "a start at the branch refused for unsaved work tells the owner once per invocation and is tried again at the probe",
			control: "a refused start at the branch tells the owner nothing",
			start:   refusedStart,
			steps: []step{
				{NewPrepared(2300, Prepared{Effect: 4, Obs: obs(1, 2), Outcome: PrepareRefused}), refused, []Effect{
					openNotice(5, refusedNotice, 2, owner), refusedPublish, work(7, agentA, Work{Owes: true, Quiet: true}), alarm(8, 2300+30_000)}},
				{NewTick(2300 + 30_000), reprepare, []Effect{prepare(9, agentA, 1, taskA, 1), work(10, agentA, Work{Busy: true, Owes: true}), alarm(11, 0)}},
				{NewPrepared(2400+30_000, Prepared{Effect: 9, Obs: obs(1, 3), Outcome: PrepareRefused}), refusedAgain, []Effect{
					work(12, agentA, Work{Owes: true, Quiet: true}), alarm(13, 2400+60_000)}},
			},
		},
	}
}
