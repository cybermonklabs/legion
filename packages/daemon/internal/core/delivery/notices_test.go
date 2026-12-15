package delivery

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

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
	return Effect{ID: id, Kind: EffectOpen, Open: core.Open{Kind: KindNotice, Subject: core.DeliveryNoticeSubject(to, subject), Episode: episode, Owner: to, WorkLimit: core.NoticeBound}}
}

func carried(id core.EffectID, notice, agent string, launch int64, to string, episode int64) Effect {
	payload := NoticeCarried{Notice: notice, Agent: agent, Launch: launch, Episode: episode}
	if episode != 0 {
		payload.Subject = core.DeliveryNoticeSubject(to, notice)
	}
	return Effect{ID: id, Kind: EffectNoticeCarried, NoticeCarried: payload}
}

func architect() Session {
	return idle(owner, "architect", 1)
}

func controller() Session {
	c := idle(ctl, "controller", 1)
	c.Facts.Controller, c.Facts.Owner, c.Facts.Owners = true, operator, nil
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
		Owed: []Owed{{Kind: KindNotice, Subject: core.DeliveryNoticeSubject(agentA, noticeA), Episode: 1}}}
	if phase == NoticePublishing {
		s.Notices[0].Attempt.Effect = 5
		s.Pending = []Pending{{ID: 5, Kind: EffectPublish, Begun: true}}
	} else {
		s.Notices[0].Attempt.AcceptedAt = 1500
	}
	return s
}

func noticeCarriageSequence() sequence {
	start := publishedTo([]Session{idle(agentA, "implementer", 1)}, agentA, NoticeAccepted)
	start.Sessions[0].Needs = []string{noticeA}
	shownState := with(start, func(s *State) {
		s.Now = 2000
		s.Notices[0].Attempt.Shown = true
	})
	carriedState := with(start, func(s *State) {
		s.Now, s.LastEffect = 2050, 8
		s.Sessions[0].Needs, s.Sessions[0].Seen = nil, obs(1, 1)
		s.Notices, s.Owed = nil, nil
	})
	shown := NoticeShown{Agent: agentA, Launch: 1, Notice: noticeA, Attempt: 1}
	return sequence{
		name:    "carriage at the turn's end removes the local notice obligation and reports carriage without a notice close",
		control: "the turn_ended that carries the notice emits a close for it",
		start:   start,
		steps: []step{
			{NewNoticeShown(2000, shown), shownState, nil},
			{NewTurnEnded(2050, turnOf(obs(1, 1))), carriedState, []Effect{progress(6, agentA), noNeed(7, agentA, noticeA),
				carried(8, noticeA, agentA, 1, agentA, 1)}},
			{NewNoticeShown(2100, shown), with(carriedState, func(s *State) { s.Now = 2100 }), nil},
		},
	}
}

func TestNoticeCarriageCaseCatchesNoticeClose(t *testing.T) {
	t.Parallel()
	c := noticeCarriageSequence()
	if d := firstDifference(Step, c); d != "" {
		t.Fatal(d)
	}
	withClose := func(l Limits, s State, e Event) (State, []Effect) {
		next, effects := Step(l, s, e)
		for _, effect := range effects {
			if effect.Kind == EffectNoticeCarried {
				effects = append(effects, Effect{Kind: EffectClose, Close: core.Close{
					Kind: KindNotice, Subject: effect.NoticeCarried.Notice, Episode: 1, Outcome: core.Outcome("carried"),
				}})
				break
			}
		}
		return next, effects
	}
	if d := firstDifference(withClose, c); d == "" {
		t.Fatal("carriage case did not catch a planted notice close")
	} else {
		t.Logf("planted notice close detected: %s", d)
	}
}

func TestReroutedCarriageCaseCatchesRecipientSubject(t *testing.T) {
	t.Parallel()
	const name = "a rerouted notice reports its original recipient's obligation when the controller carries it"
	var c sequence
	for _, candidate := range notices() {
		if candidate.name == name {
			c = candidate
			break
		}
	}
	if c.name == "" {
		t.Fatal("rerouted carriage case not found")
	}
	if d := firstDifference(Step, c); d != "" {
		t.Fatal(d)
	}
	recipientSubject := func(l Limits, s State, e Event) (State, []Effect) {
		next, effects := Step(l, s, e)
		for i := range effects {
			if effects[i].Kind == EffectNoticeCarried {
				c := &effects[i].NoticeCarried
				c.Subject = core.DeliveryNoticeSubject(c.Agent, c.Notice)
			}
		}
		return next, effects
	}
	if d := firstDifference(recipientSubject, c); d == "" {
		t.Fatal("rerouted carriage case did not catch a subject based on the route recipient")
	}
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
		s.Owed = []Owed{{Kind: KindNotice, Subject: core.DeliveryNoticeSubject(agentA, noticeA), Episode: 1}}
		s.Pending = []Pending{{ID: 2, Kind: EffectPublish}}
	})

	controllerAccepted := with(toController, func(s *State) {
		s.Now = 2100
		s.Notices[0].Phase = NoticeAccepted
		s.Notices[0].Attempt.Effect = 0
		s.Notices[0].Attempt.AcceptedAt = 2100
		s.Pending = nil
	})
	controllerShown := with(controllerAccepted, func(s *State) {
		s.Now = 2200
		s.Notices[0].Attempt.Shown = true
	})
	controllerCarried := with(controllerAccepted, func(s *State) {
		s.Now, s.LastEffect = 2250, 4
		s.Sessions[2].Seen = obs(1, 1)
		s.Notices, s.Owed = nil, nil
	})

	// The operator cases: no session says Controller; or the controller runs and a notice is to the operator.
	noControllerStart := State{Now: 1000, Sessions: []Session{architect(), backlogged}}
	atOperator := with(noControllerStart, func(s *State) {
		s.Now, s.LastEffect, s.LastSeq, s.LastEpisode = 2000, 1, 1, 1
		n := noticeTo(noticeA, agentA)
		n.Route = operator
		s.Notices = []Notice{n}
		s.Owed = []Owed{{Kind: KindNotice, Subject: core.DeliveryNoticeSubject(agentA, noticeA), Episode: 1}}
	})
	ctlBooting := Facts{Launch: 1, Recipient: true, Controller: true, Owner: operator, Role: "controller"}
	ctlNeeded := with(atOperator, func(s *State) {
		s.Now, s.LastEffect = 3000, 3
		s.Sessions = append(s.Sessions, Session{Agent: ctl, Known: true, Facts: ctlBooting, Activity: ActivityUnknown,
			Needs: []string{noticeA}, Told: Work{Busy: true}})
		s.Notices[0].Route = ctl
	})
	ctlUp := with(ctlNeeded, func(s *State) {
		s.Now, s.LastEffect = 3100, 4
		c := &s.Sessions[2]
		c.Launch, c.Up, c.Activity, c.Told = 1, true, ActivityIdle, Work{Quiet: true}
	})
	ctlPublishing := with(ctlUp, func(s *State) {
		s.LastEffect = 5
		s.Sessions[2].Facts = controller().Facts
		n := &s.Notices[0]
		n.Phase, n.Attempts, n.Attempt = NoticePublishing, 1, Attempt{N: 1, Recipient: ctl, Launch: 1, Effect: 5}
		s.Pending = []Pending{{ID: 5, Kind: EffectPublish}}
	})
	controllerRunning := State{Now: 1000, Sessions: []Session{controller()}}
	toOperator := with(controllerRunning, func(s *State) {
		s.Now, s.LastEffect, s.LastSeq, s.LastEpisode = 2000, 1, 1, 1
		n := noticeTo(noticeA, operator)
		n.Route = operator
		s.Notices = []Notice{n}
		s.Owed = []Owed{{Kind: KindNotice, Subject: core.DeliveryNoticeSubject(operator, noticeA), Episode: 1}}
	})
	// An agent whose key is the operator's word: up, ready and a recipient.
	operatorKeyed := State{Now: 1000, Sessions: []Session{idle(operator, "worker", 1)}}
	waitsForPerson := with(operatorKeyed, func(s *State) {
		s.Now, s.LastEffect, s.LastSeq, s.LastEpisode = 2000, 1, 1, 1
		n := noticeTo(noticeA, operator)
		n.Route = operator
		s.Notices = []Notice{n}
		s.Owed = []Owed{{Kind: KindNotice, Subject: core.DeliveryNoticeSubject(operator, noticeA), Episode: 1}}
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
		s.Owed = []Owed{{Kind: KindNotice, Subject: core.DeliveryNoticeSubject(agentA, noticeA), Episode: 1}}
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
	shownA := with(acceptedNotice, func(s *State) {
		s.Now = 4300
		s.Notices[0].Attempt.Shown = true
	})
	carriedA := with(acceptedNotice, func(s *State) {
		s.Now, s.LastEffect = 4400, 7
		s.Sessions[0].Needs, s.Sessions[0].Seen = nil, obs(1, 1)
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

	// The needs-order case: agentA and the controller boot; outbox:1 waits for agentA, outbox:2 (to an
	// agent with no session) for the controller, when agentA's issue goes to backlog.
	const (
		first  = "outbox:1"
		second = "outbox:2"
	)
	bootingCtl := Session{Agent: ctl, Known: true, Facts: ctlBooting, Activity: ActivityUnknown, Told: Work{Busy: true}}
	bothBooting := State{Now: 1000, Sessions: []Session{bootingA, bootingCtl}}
	firstNeeded := with(bothBooting, func(s *State) {
		s.Now, s.LastEffect, s.LastSeq, s.LastEpisode = 2000, 2, 1, 1
		s.Sessions[0].Needs = []string{first}
		n := noticeTo(first, agentA)
		n.Route = agentA
		s.Notices = []Notice{n}
		s.Owed = []Owed{{Kind: KindNotice, Subject: core.DeliveryNoticeSubject(agentA, first), Episode: 1}}
	})
	secondNeeded := with(firstNeeded, func(s *State) {
		s.Now, s.LastEffect, s.LastSeq, s.LastEpisode = 2100, 4, 2, 2
		s.Sessions[1].Needs = []string{second}
		n := noticeTo(second, agentB)
		n.Seq, n.Route = 2, ctl
		s.Notices = append(s.Notices, n)
		s.Owed = append(s.Owed, Owed{Kind: KindNotice, Subject: core.DeliveryNoticeSubject(agentB, second), Episode: 2})
	})
	backlogBooting := bootingA.Facts
	backlogBooting.Recipient, backlogBooting.Blocked = false, "backlog"
	bothAtController := with(secondNeeded, func(s *State) {
		s.Now, s.LastEffect = 2200, 6
		s.Sessions[0].Facts, s.Sessions[0].Needs = backlogBooting, nil
		s.Sessions[1].Needs = []string{first, second}
		s.Notices[0].Route = ctl
	})

	// The publishing withdrawal: noticeA's publish to agentA has begun when its producer withdraws it.
	publishingStart := publishedTo([]Session{idle(agentA, "implementer", 1)}, agentA, NoticePublishing)
	withdrawnPublishing := with(publishingStart, func(s *State) {
		s.Now, s.LastEffect = 2000, 6
		s.Notices, s.Owed = nil, nil
		s.Pending[0].Cancel = true
	})
	failedAfterWithdrawal := with(withdrawnPublishing, func(s *State) {
		s.Now, s.Pending = 2100, nil
	})
	shownWhilePublishing := with(publishingStart, func(s *State) {
		s.Now = 2000
		s.Notices[0].Attempt.Shown = true
	})
	carriedWhilePublishing := with(publishingStart, func(s *State) {
		s.Now, s.LastEffect = 2050, 7
		s.Sessions[0].Seen = obs(1, 1)
		s.Notices, s.Owed = nil, nil
	})
	answeredAfterCarried := with(carriedWhilePublishing, func(s *State) {
		s.Now, s.Pending = 2100, nil
	})
	acceptedAfterShown := with(shownWhilePublishing, func(s *State) {
		s.Now, s.Pending = 2100, nil
		n := &s.Notices[0]
		n.Phase, n.Attempt.Effect, n.Attempt.AcceptedAt = NoticeAccepted, 0, 2100
	})
	carriedAfterAccepted := with(carriedWhilePublishing, func(s *State) {
		s.Now, s.Pending = 2200, nil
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

	// The death case: agentA's launch 1 ends after it accepted the notice. Its launch 2 holds the
	// relaunch record beside the notice, since launch 1 ended.
	const deathRecord = "relaunch:" + agentA + ":2"
	deathStart := publishedTo([]Session{idle(agentA, "implementer", 1)}, agentA, NoticeAccepted)
	voided := with(deathStart, func(s *State) {
		s.Now, s.LastEffect = 2000, 7
		a := &s.Sessions[0]
		a.Up, a.Activity, a.Needs, a.Told = false, ActivityUnknown, []string{noticeA}, Work{Busy: true}
		a.EndToTell = "stopped" // the down names no cause: its launch ended, told as stopped
		n := &s.Notices[0]
		n.Phase, n.Attempt = NoticeWaiting, Attempt{}
	})
	up2 := with(voided, func(s *State) {
		s.Now, s.LastEffect, s.LastSeq, s.LastEpisode = 3000, 9, 2, 2
		a := &s.Sessions[0]
		a.Launch, a.Up, a.Activity, a.Told = 2, true, ActivityIdle, Work{Owes: true, Queued: true, Quiet: true}
		s.Tasks = []Task{{ID: deathRecord, Agent: agentA, Seq: 2, Phase: TaskQueued}}
		s.Owed = append([]Owed{owedDeliver(deathRecord, 2, deathRecord)}, s.Owed...)
	})
	republished := with(up2, func(s *State) {
		s.LastEffect = 12
		a := &s.Sessions[0]
		a.Facts, a.Told = readyFacts("implementer", 2), Work{Busy: true, Owes: true}
		u := &s.Tasks[0]
		u.Phase, u.Effect, u.Inv = TaskRendering, 10, Invocation{ID: 1, Launch: 2}
		n := &s.Notices[0]
		n.Phase, n.Attempts, n.Attempt = NoticePublishing, 2, Attempt{N: 2, Recipient: agentA, Launch: 2, Effect: 11}
		s.Pending = []Pending{{ID: 10, Kind: EffectRender}, {ID: 11, Kind: EffectPublish}}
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
	const refusedNotice = "refused:" + agentA + "/" + taskA + ":1"
	const refusedCause = "the working copy holds work; its start at the branch was refused"
	refused := with(refusedStart, func(s *State) {
		s.Now, s.LastEffect, s.LastSeq, s.LastEpisode, s.Alarm = 2300, 8, 2, 2, 2300+30_000
		a := &s.Sessions[1]
		a.Seen, a.Told = obs(1, 2), Work{Owes: true, Quiet: true}
		u := &s.Tasks[0]
		u.Phase, u.Effect, u.SendAt, u.Inv.RefusalTold = TaskQueued, 0, 2300+30_000, true
		s.Notices = []Notice{{ID: refusedNotice, To: owner, Seq: 2, Route: owner, Phase: NoticePublishing, Attempts: 1,
			Attempt: Attempt{N: 1, Recipient: owner, Launch: 1, Effect: 6}, Cause: refusedCause}}
		s.Owed = []Owed{owedDeliver(taskA, 1, taskA), {Kind: KindNotice, Subject: core.DeliveryNoticeSubject(owner, refusedNotice), Episode: 2}}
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

	// The refusal told once: the owner's turn carries the refusal's notice before the probe.
	refusalAccepted := with(refused, func(s *State) {
		s.Now = 2350
		n := &s.Notices[0]
		n.Phase, n.Attempt.Effect, n.Attempt.AcceptedAt = NoticeAccepted, 0, 2350
		s.Pending = nil
	})
	refusalShown := with(refusalAccepted, func(s *State) {
		s.Now = 2400
		s.Notices[0].Attempt.Shown = true
	})
	refusalCarried := with(refusalAccepted, func(s *State) {
		s.Now, s.LastEffect = 2450, 10
		s.Sessions[0].Seen = obs(1, 1)
		s.Notices, s.Owed = nil, s.Owed[:1]
	})
	reprepareAfterCarry := with(refusalCarried, func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 2300+30_000, 13, 0
		s.Sessions[1].Told = Work{Busy: true, Owes: true}
		u := &s.Tasks[0]
		u.Phase, u.Effect = TaskPreparing, 11
		s.Pending = []Pending{{ID: 11, Kind: EffectPrepare}}
	})
	refusedAfterCarry := with(reprepareAfterCarry, func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 2400+30_000, 15, 2400+60_000
		s.Sessions[1].Seen, s.Sessions[1].Told = obs(1, 3), Work{Owes: true, Quiet: true}
		u := &s.Tasks[0]
		u.Phase, u.Effect, u.SendAt = TaskQueued, 0, 2400+60_000
		s.Pending = nil
	})

	// The two-refusals case: agentA (owned by the architect, who is up) and agentB (owned by an
	// architect with no session) each prepare a start at the branch, for a task of bTask's id.
	const ownerB = "LEG-2/architect"
	refusalPair := func(bTask string) State {
		a := idle(agentA, "implementer", 1)
		a.Told = Work{Busy: true, Owes: true}
		b := idle(agentB, "tester", 1)
		b.Facts.Owner, b.Facts.Owners, b.Told = ownerB, []string{ownerB}, Work{Busy: true, Owes: true}
		preparing := func(agent, id, role string, seq int64, effect core.EffectID) Task {
			return Task{ID: id, Agent: agent, Seq: seq, Run: runA, Role: role, Entry: 1, Assignment: startAtAssignment(),
				Phase: TaskPreparing, Inv: Invocation{ID: 1, Launch: 1, Rendered: true, Digest: "d1"}, Effect: effect}
		}
		return State{Now: 2300, LastEffect: 5, LastSeq: 2, LastEpisode: 2, Sessions: []Session{architect(), a, b},
			Tasks: []Task{preparing(agentA, taskA, "implementer", 1, 4), preparing(agentB, bTask, "tester", 2, 5)},
			Owed: []Owed{owedDeliver(taskA, 1, taskA), {Kind: KindDeliver, Subject: deliverSubject(agentB, bTask), Episode: 2,
				Carrier: deliverSubject(agentB, bTask)}},
			Pending: []Pending{{ID: 4, Kind: EffectPrepare}, {ID: 5, Kind: EffectPrepare}}}
	}
	refusalOf := func(agent, task string) string { return "refused:" + agent + "/" + task + ":1" }
	aRefused := func(bTask string) State {
		return with(refusalPair(bTask), func(s *State) {
			s.Now, s.LastEffect, s.LastSeq, s.LastEpisode, s.Alarm = 2400, 9, 3, 3, 2400+30_000
			s.Sessions[1].Seen, s.Sessions[1].Told = obs(1, 1), Work{Owes: true, Quiet: true}
			u := &s.Tasks[0]
			u.Phase, u.Effect, u.SendAt, u.Inv.RefusalTold = TaskQueued, 0, 2400+30_000, true
			s.Notices = []Notice{{ID: refusalOf(agentA, taskA), To: owner, Seq: 3, Route: owner, Phase: NoticePublishing,
				Attempts: 1, Attempt: Attempt{N: 1, Recipient: owner, Launch: 1, Effect: 7}, Cause: refusedCause}}
			s.Owed = append(s.Owed, Owed{Kind: KindNotice, Subject: core.DeliveryNoticeSubject(owner, refusalOf(agentA, taskA)), Episode: 3})
			s.Pending = []Pending{{ID: 5, Kind: EffectPrepare}, {ID: 7, Kind: EffectPublish}}
		})
	}
	bRefused := func(bTask string) State {
		return with(aRefused(bTask), func(s *State) {
			s.Now, s.LastEffect, s.LastSeq, s.LastEpisode = 2500, 11, 4, 4
			s.Sessions[2].Seen, s.Sessions[2].Told = obs(1, 1), Work{Owes: true, Quiet: true}
			u := &s.Tasks[1]
			u.Phase, u.Effect, u.SendAt, u.Inv.RefusalTold = TaskQueued, 0, 2500+30_000, true
			s.Notices = append(s.Notices, Notice{ID: refusalOf(agentB, bTask), To: ownerB, Seq: 4, Route: operator,
				Phase: NoticeWaiting, Cause: refusedCause})
			s.Owed = append(s.Owed, Owed{Kind: KindNotice, Subject: core.DeliveryNoticeSubject(ownerB, refusalOf(agentB, bTask)), Episode: 4})
			s.Pending = []Pending{{ID: 7, Kind: EffectPublish}}
		})
	}
	refusalsSteps := func(bTask string) []step {
		publishA := publish(7, refusalOf(agentA, taskA), 1, owner, 1)
		publishA.Publish.Cause = refusedCause
		return []step{
			{NewPrepared(2400, Prepared{Effect: 4, Obs: obs(1, 1), Outcome: PrepareRefused}), aRefused(bTask), []Effect{
				openNotice(6, refusalOf(agentA, taskA), 3, owner), publishA, work(8, agentA, Work{Owes: true, Quiet: true}),
				alarm(9, 2400+30_000)}},
			{NewPrepared(2500, Prepared{Effect: 5, Obs: obs(1, 1), Outcome: PrepareRefused}), bRefused(bTask), []Effect{
				openNotice(10, refusalOf(agentB, bTask), 4, ownerB), work(11, agentB, Work{Owes: true, Quiet: true})}},
		}
	}
	aShown := with(bRefused(taskA), func(s *State) {
		s.Now = 2600
		s.Notices[0].Attempt.Shown = true
	})
	aCarried := with(bRefused(taskA), func(s *State) {
		s.Now, s.LastEffect = 2650, 13
		s.Sessions[0].Seen = obs(1, 1)
		s.Notices = s.Notices[1:]
		s.Owed = append(s.Owed[:2:2], s.Owed[3])
	})
	bothReprepared := with(aCarried, func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 2500+30_000, 18, 0
		s.Sessions[1].Told, s.Sessions[2].Told = Work{Busy: true, Owes: true}, Work{Busy: true, Owes: true}
		s.Tasks[0].Phase, s.Tasks[0].Effect = TaskPreparing, 14
		s.Tasks[1].Phase, s.Tasks[1].Effect = TaskPreparing, 15
		s.Pending = []Pending{{ID: 7, Kind: EffectPublish}, {ID: 14, Kind: EffectPrepare}, {ID: 15, Kind: EffectPrepare}}
	})
	bRefusedAgain := with(bothReprepared, func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 2600+30_000, 20, 2600+60_000
		s.Sessions[2].Seen, s.Sessions[2].Told = obs(1, 2), Work{Owes: true, Quiet: true}
		u := &s.Tasks[1]
		u.Phase, u.Effect, u.SendAt = TaskQueued, 0, 2600+60_000
		s.Pending = s.Pending[:2]
	})

	return []sequence{
		noticeCarriageSequence(),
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
			name:    "a rerouted notice reports its original recipient's obligation when the controller carries it",
			control: "the carried obligation is qualified by the route recipient instead of the original To",
			start:   blockedStart,
			steps: []step{
				{NewNoticeReady(2000, readyNotice(noticeA, agentA)), toController, []Effect{openNotice(1, noticeA, 1, agentA),
					publish(2, noticeA, 1, ctl, 1)}},
				{NewPublished(2100, 2, PublishAccepted), controllerAccepted, nil},
				{NewNoticeShown(2200, NoticeShown{Agent: ctl, Launch: 1, Notice: noticeA, Attempt: 1}), controllerShown, nil},
				{NewTurnEnded(2250, Turn{Agent: ctl, Launch: 1, Obs: obs(1, 1)}), controllerCarried,
					[]Effect{progress(3, ctl), {ID: 4, Kind: EffectNoticeCarried, NoticeCarried: NoticeCarried{
						Notice: noticeA, Agent: ctl, Launch: 1, Subject: "delivery:" + agentA + "/" + noticeA, Episode: 1,
					}}}},
			},
		},
		{
			name:    "with no controller session, a notice to a blocked agent routes to the operator, and nothing is published or needed",
			control: "with no controller session the controller's key is \"\", so the notice has no route",
			start:   noControllerStart,
			steps: []step{
				{NewNoticeReady(2000, readyNotice(noticeA, agentA)), atOperator, []Effect{openNotice(1, noticeA, 1, agentA)}},
			},
		},
		{
			name:    "a notice to the operator routes to the operator, not to the running controller",
			control: "a notice to the operator routes as one to an agent with no session: to the controller",
			start:   controllerRunning,
			steps: []step{
				{NewNoticeReady(2000, readyNotice(noticeA, operator)), toOperator, []Effect{openNotice(1, noticeA, 1, operator)}},
			},
		},
		{
			name:    "a notice routed to the operator is neither published nor needed, even where an agent's key is the operator's word",
			control: "the operator is reachable as any agent is, so that agent's session gets the notice",
			start:   operatorKeyed,
			steps: []step{
				{NewNoticeReady(2000, readyNotice(noticeA, operator)), waitsForPerson, []Effect{openNotice(1, noticeA, 1, operator)}},
			},
		},
		{
			name: "a notice waiting at the operator moves to the controller at the controller's first facts, and is " +
				"published once the controller is ready",
			control: "a notice routed to the operator is never routed again",
			start:   atOperator,
			steps: []step{
				{NewFacts(3000, ctl, ctlBooting), ctlNeeded, []Effect{need(2, ctl, noticeA), work(3, ctl, Work{Busy: true})}},
				{NewUp(3100, Up{Agent: ctl, Launch: 1}), ctlUp, []Effect{work(4, ctl, Work{Quiet: true})}},
				{NewFacts(3100, ctl, controller().Facts), ctlPublishing, []Effect{publish(5, noticeA, 1, ctl, 1)}},
			},
		},
		{
			name: "a notice waiting for a booting agent asks for it once and the step settles; only the report of that " +
				"attempt in that launch marks it shown, and that launch's turn_ended carries it",
			control: "need is sent at every round while the agent is not reachable; or a report of another launch marks the notice shown",
			start:   bootStart,
			steps: []step{
				{NewNoticeReady(2000, readyNotice(noticeA, agentA)), needed, []Effect{openNotice(1, noticeA, 1, agentA), need(2, agentA, noticeA)}},
				{NewTick(3000), with(needed, func(s *State) { s.Now = 3000 }), nil},
				{NewUp(4000, Up{Agent: agentA, Launch: 1}), upA, []Effect{work(3, agentA, Work{Quiet: true})}},
				{NewFacts(4000, agentA, readyFacts("implementer", 1)), publishingA, []Effect{publish(4, noticeA, 1, agentA, 1)}},
				{NewPublished(4100, 4, PublishAccepted), acceptedNotice, nil},
				{NewNoticeShown(4200, NoticeShown{Agent: agentA, Launch: 2, Notice: noticeA, Attempt: 1}),
					with(acceptedNotice, func(s *State) { s.Now = 4200 }), nil},
				{NewNoticeShown(4300, NoticeShown{Agent: agentA, Launch: 1, Notice: noticeA, Attempt: 1}), shownA, nil},
				{NewTurnEnded(4400, turnOf(obs(1, 1))), carriedA, []Effect{progress(5, agentA), noNeed(6, agentA, noticeA),
					carried(7, noticeA, agentA, 1, agentA, 1)}},
			},
		},
		{
			name: "a block that reroutes a needed notice to the controller takes its need back and adds it beside the " +
				"controller's need of a later notice, in id order",
			control: "a need is appended to the session's Needs rather than put in id order",
			start:   bothBooting,
			steps: []step{
				{NewNoticeReady(2000, readyNotice(first, agentA)), firstNeeded, []Effect{openNotice(1, first, 1, agentA),
					need(2, agentA, first)}},
				{NewNoticeReady(2100, readyNotice(second, agentB)), secondNeeded, []Effect{openNotice(3, second, 2, agentB),
					need(4, ctl, second)}},
				{NewFacts(2200, agentA, backlogBooting), bothAtController, []Effect{noNeed(5, agentA, first), need(6, ctl, first)}},
			},
		},
		{
			name:    "a withdrawn waiting notice is removed, its need taken back and its wait mooted",
			control: "a withdrawn notice stays, its wait open",
			start:   bootStart,
			steps: []step{
				{NewNoticeReady(2000, readyNotice(noticeA, agentA)), needed, []Effect{openNotice(1, noticeA, 1, agentA), need(2, agentA, noticeA)}},
				{NewNoticeWithdrawn(2100, noticeA, "superseded"), withdrawnWaiting, []Effect{noNeed(3, agentA, noticeA),
					{ID: 4, Kind: EffectMoot, Moot: core.Moot{Kind: KindNotice, Subject: core.DeliveryNoticeSubject(agentA, noticeA), Episode: 1, By: core.TaskWithdrawn}}}},
			},
		},
		{
			name:    "a withdrawn accepted notice is removed, so a later report of its attempt and its turn's end carry nothing",
			control: "a withdrawn accepted notice stays, and its later report and turn's end carry it",
			start:   acceptedNotice,
			steps: []step{
				{NewNoticeWithdrawn(4200, noticeA, "superseded"), withdrawnAccepted, []Effect{noNeed(5, agentA, noticeA),
					{ID: 6, Kind: EffectMoot, Moot: core.Moot{Kind: KindNotice, Subject: core.DeliveryNoticeSubject(agentA, noticeA), Episode: 1, By: core.TaskWithdrawn}}}},
				{NewNoticeShown(4300, NoticeShown{Agent: agentA, Launch: 1, Notice: noticeA, Attempt: 1}),
					with(withdrawnAccepted, func(s *State) { s.Now = 4300 }), nil},
				{NewTurnEnded(4400, turnOf(obs(1, 1))), with(withdrawnAccepted, func(s *State) {
					s.Now, s.LastEffect, s.Sessions[0].Seen = 4400, 7, obs(1, 1)
				}), []Effect{progress(7, agentA)}},
			},
		},
		{
			name: "a withdrawn notice whose publish has begun is removed and its publish cancelled, and the publish's " +
				"failure sends nothing again",
			control: "notice_withdrawn keeps a publishing notice until its publish answers, so the failure puts it back " +
				"to wait and it is published again",
			start: publishingStart,
			steps: []step{
				{NewNoticeWithdrawn(2000, noticeA, "superseded"), withdrawnPublishing, []Effect{
					{ID: 6, Kind: EffectMoot, Moot: core.Moot{Kind: KindNotice, Subject: core.DeliveryNoticeSubject(agentA, noticeA), Episode: 1, By: core.TaskWithdrawn}}}},
				{NewPublished(2100, 5, PublishFailed), failedAfterWithdrawal, nil},
				{NewTick(2100 + 30_000), with(failedAfterWithdrawal, func(s *State) { s.Now = 2100 + 30_000 }), nil},
			},
		},
		{
			name: "the report of a publishing attempt that comes before the publish's result marks it shown, its turn's " +
				"end carries the notice, and the result then only leaves Pending",
			control: "only an accepted notice's report is kept, so the early report is dropped and the turn's end " +
				"carries nothing",
			start: publishingStart,
			steps: []step{
				{NewNoticeShown(1900, NoticeShown{Agent: agentA, Launch: 2, Notice: noticeA, Attempt: 1}),
					with(publishingStart, func(s *State) { s.Now = 1900 }), nil},
				{NewNoticeShown(2000, NoticeShown{Agent: agentA, Launch: 1, Notice: noticeA, Attempt: 1}), shownWhilePublishing, nil},
				{NewTurnEnded(2050, turnOf(obs(1, 1))), carriedWhilePublishing, []Effect{progress(6, agentA),
					carried(7, noticeA, agentA, 1, agentA, 1)}},
				{NewPublished(2100, 5, PublishAccepted), answeredAfterCarried, nil},
			},
		},
		{
			name: "a report that comes before the publish's result stays marked when the publish is accepted, and the " +
				"turn's end then carries the notice",
			control: "the publish's acceptance starts a new attempt record, so the show is lost and the turn's end " +
				"carries nothing",
			start: publishingStart,
			steps: []step{
				{NewNoticeShown(2000, NoticeShown{Agent: agentA, Launch: 1, Notice: noticeA, Attempt: 1}), shownWhilePublishing, nil},
				{NewPublished(2100, 5, PublishAccepted), acceptedAfterShown, nil},
				{NewTurnEnded(2200, turnOf(obs(1, 1))), carriedAfterAccepted, []Effect{progress(6, agentA),
					carried(7, noticeA, agentA, 1, agentA, 1)}},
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
			name: "a recipient whose launch ends after it accepted the notice is asked for again and gets it on its next " +
				"launch, beside the relaunch record that launch's end owes",
			control: "a down leaves the attempt it ended accepted, so the notice waits for a turn of a dead launch",
			start:   deathStart,
			steps: []step{
				{NewDown(2000, Down{Agent: agentA, Launch: 1, Cut: true}), voided, []Effect{need(6, agentA, noticeA), work(7, agentA, Work{Busy: true})}},
				{NewUp(3000, Up{Agent: agentA, Launch: 2}), up2, []Effect{openDeliver(8, deathRecord, 2, core.DeliverBound),
					work(9, agentA, Work{Owes: true, Queued: true, Quiet: true})}},
				{NewFacts(3000, agentA, readyFacts("implementer", 2)), republished, []Effect{render(10, agentA, deathRecord, 1),
					publish(11, noticeA, 2, agentA, 2), work(12, agentA, Work{Busy: true, Owes: true})}},
			},
		},
		{
			name: "a telling notice opens no wait, a report of an earlier episode's notice carries nothing of it, and its " +
				"own report is told to the composed step at its turn's end",
			control: "a report is matched to a notice by attempt and recipient alone, so the earlier episode's report carries the later notice",
			start:   tellingStart,
			steps: []step{
				{NewNoticeReady(2000, telling), tellingPublishing, []Effect{tellingPublish}},
				{NewPublished(2100, 1, PublishAccepted), tellingAccepted, nil},
				{NewNoticeShown(2200, NoticeShown{Agent: owner, Launch: 1, Notice: "ob:deliver:1", Attempt: 1}),
					with(tellingAccepted, func(s *State) { s.Now = 2200 }), nil},
				{NewNoticeShown(2300, NoticeShown{Agent: owner, Launch: 1, Notice: told2, Attempt: 1}),
					with(tellingAccepted, func(s *State) { s.Now, s.Notices[0].Attempt.Shown = 2300, true }), nil},
				{NewTurnEnded(2400, Turn{Agent: owner, Launch: 1, Obs: obs(1, 1)}),
					with(tellingAccepted, func(s *State) { s.Now, s.LastEffect, s.Notices, s.Sessions[0].Seen = 2400, 3, nil, obs(1, 1) }),
					[]Effect{progress(2, owner), carried(3, told2, owner, 1, "", 0)}},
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
		{
			name: "a refusal's notice carried to the owner is not told again when the same invocation's start is " +
				"refused again",
			control: "a refusal adds its notice whenever none of that id is owed, so the refusal after the carriage " +
				"opens and publishes the same notice again",
			start: refused,
			steps: []step{
				{NewPublished(2350, 6, PublishAccepted), refusalAccepted, nil},
				{NewNoticeShown(2400, NoticeShown{Agent: owner, Launch: 1, Notice: refusedNotice, Attempt: 1}), refusalShown, nil},
				{NewTurnEnded(2450, Turn{Agent: owner, Launch: 1, Obs: obs(1, 1)}), refusalCarried,
					[]Effect{progress(9, owner), carried(10, refusedNotice, owner, 1, owner, 2)}},
				{NewTick(2300 + 30_000), reprepareAfterCarry, []Effect{prepare(11, agentA, 1, taskA, 1),
					work(12, agentA, Work{Busy: true, Owes: true}), alarm(13, 0)}},
				{NewPrepared(2400+30_000, Prepared{Effect: 11, Obs: obs(1, 3), Outcome: PrepareRefused}), refusedAfterCarry,
					[]Effect{work(14, agentA, Work{Owes: true, Quiet: true}), alarm(15, 2400+60_000)}},
			},
		},
		{
			name: "two agents' refused starts for one task id each tell their own owner, and the second refusal after the " +
				"first owner's carriage still owes the other's notice",
			control: "the refusal notice's id names the task and invocation but no agent, so agentB's refusal adds no " +
				"notice and still marks its refusal told",
			start: refusalPair(taskA),
			steps: append(refusalsSteps(taskA),
				step{NewNoticeShown(2600, NoticeShown{Agent: owner, Launch: 1, Notice: refusalOf(agentA, taskA), Attempt: 1}),
					aShown, nil},
				step{NewTurnEnded(2650, Turn{Agent: owner, Launch: 1, Obs: obs(1, 1)}), aCarried,
					[]Effect{progress(12, owner), carried(13, refusalOf(agentA, taskA), owner, 1, owner, 3)}},
				step{NewTick(2500 + 30_000), bothReprepared, []Effect{prepare(14, agentA, 1, taskA, 1), prepare(15, agentB, 1, taskA, 1),
					work(16, agentA, Work{Busy: true, Owes: true}), work(17, agentB, Work{Busy: true, Owes: true}), alarm(18, 0)}},
				step{NewPrepared(2600+30_000, Prepared{Effect: 15, Obs: obs(1, 2), Outcome: PrepareRefused}), bRefusedAgain,
					[]Effect{work(19, agentB, Work{Owes: true, Quiet: true}), alarm(20, 2600+60_000)}}),
		},
		{
			name:    "two agents' refused starts for different task ids each tell their own owner",
			control: "the refusal notice's id names the invocation alone, so the second task's refusal adds no notice",
			start:   refusalPair(taskB),
			steps:   refusalsSteps(taskB),
		},
	}
}
