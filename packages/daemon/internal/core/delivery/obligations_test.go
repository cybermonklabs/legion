package delivery

import "github.com/sjawhar/legion/daemon/internal/core"

func openTwice(step stepper) stepper {
	return func(l Limits, s State, e Event) (State, []Effect) {
		next, effects := step(l, s, e)
		var doubled []Effect
		for _, eff := range effects {
			doubled = append(doubled, eff)
			if eff.Kind == EffectOpen {
				doubled = append(doubled, eff)
			}
		}
		return next, doubled
	}
}

func waitEnded(id core.EffectID, agent, task string) Effect {
	return Effect{ID: id, Kind: EffectWaitEnded, WaitEnded: WaitEnded{Agent: agent, Cause: "task", Task: task}}
}

func assignmentAt(entry int64) Assignment {
	return Assignment{Phase: "implementing", Generation: 3, Entry: entry}
}

func readyAt(task, run string, entry int64) TaskReady {
	return TaskReady{Task: task, Agent: agentA, Run: run, Role: "implementer", Entry: entry, Assignment: assignmentAt(entry)}
}

func taskAt(task, run string, seq, entry int64) Task {
	return Task{ID: task, Agent: agentA, Seq: seq, Run: run, Role: "implementer", Entry: entry, Assignment: assignmentAt(entry), Phase: TaskQueued}
}

func obligations() []sequence {
	// The supersession case: taskB, entry 2 of the same run and role, comes while taskA waits.
	superseded := with(queuedBehindTurn(), func(s *State) {
		s.Now, s.LastSeq = 2100, 2
		s.Sessions[0].Entries = []RoleEntry{{Role: "implementer", Given: 2}}
		s.Tasks = []Task{taskAt(taskB, runA, 2, 2)}
		s.Owed = []Owed{owedDeliver(taskA, 1, taskB)}
	})
	supersederRendering := with(superseded, func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 3000, 6, 0
		a := &s.Sessions[0]
		a.Activity, a.Seen, a.Told = ActivityIdle, obs(1, 1), Work{Busy: true, Owes: true}
		u := &s.Tasks[0]
		u.Phase, u.Effect, u.Inv = TaskRendering, 4, Invocation{ID: 1, Launch: 1}
		s.Pending = []Pending{{ID: 4, Kind: EffectRender}}
	})
	supersederPrompting := with(supersederRendering, func(s *State) {
		s.Now, s.LastEffect = 3100, 7
		u := &s.Tasks[0]
		u.Phase, u.Effect, u.Sends = TaskPrompting, 7, 1
		u.Inv.Rendered, u.Inv.Digest, u.Inv.LastSend = true, "dB", 1
		s.Pending = []Pending{{ID: 7, Kind: EffectPrompt}}
	})
	supersederEnded := with(supersederPrompting, func(s *State) {
		s.Now, s.LastEffect = 3200, 11
		a := &s.Sessions[0]
		a.Seen, a.Told, a.Entries = obs(1, 2), Work{Quiet: true}, []RoleEntry{{Role: "implementer", Given: 2, Served: 2}}
		s.Tasks, s.Owed, s.Pending = nil, nil, nil
	})
	resultB := PromptResult{Agent: agentA, Launch: 1, Obs: obs(1, 2), Task: taskB, Send: 1, AgentInvoked: true, Completed: true}

	// The wait case: agentA's facts say it has a declared wait.
	waitingA := with(idleA(), func(s *State) { s.Sessions[0].Facts.Waiting = true })
	resend := readyA()
	resend.Resend = true
	waitEndedRendering := with(renderingA(), func(s *State) {
		s.Now, s.LastEffect = 2100, 4
		s.Sessions[0].Facts.Waiting = true
		s.Tasks[0].Effect = 3
		s.Pending = []Pending{{ID: 3, Kind: EffectRender}}
	})

	// The entries case: agentA was given entry 2 of its role, and is in a turn of its own.
	given2 := with(busyA(), func(s *State) { s.Sessions[0].Entries = []RoleEntry{{Role: "implementer", Given: 2}} })
	news := func(task string) TaskReady {
		return TaskReady{Task: task, Agent: agentA, Run: runA, Role: "implementer", NewsOnly: true}
	}
	newsQueued := with(given2, func(s *State) {
		s.Now, s.LastEffect, s.LastSeq, s.LastEpisode = 2100, 2, 1, 1
		s.Sessions[0].Told = Work{Busy: true, Owes: true, Queued: true}
		s.Tasks = []Task{{ID: "news:1", Agent: agentA, Seq: 1, Run: runA, Role: "implementer", NewsOnly: true, Phase: TaskQueued}}
		s.Owed = []Owed{owedDeliver("news:1", 1, "news:1")}
	})
	newsSuperseded := with(newsQueued, func(s *State) {
		s.Now, s.LastSeq = 2200, 2
		s.Sessions[0].Entries = []RoleEntry{{Role: "implementer", Given: 3}}
		s.Tasks = []Task{taskAt(taskB, runA, 2, 3)}
		s.Owed[0].Carrier = deliverSubject(agentA, taskB)
	})
	resendTaken := with(newsSuperseded, func(s *State) {
		s.Now, s.LastEffect, s.LastSeq, s.LastEpisode = 2400, 3, 3, 2
		s.Tasks = append(s.Tasks, taskAt(taskA, runA, 3, 1))
		s.Owed = append(s.Owed, owedDeliver(taskA, 2, taskA))
	})

	// The two-roles case: a tester task, entry 1, then an implementer task, entry 2, of the same run.
	testerReady := TaskReady{Task: taskB, Agent: agentA, Run: runA, Role: "tester", Entry: 1, Assignment: assignmentAt(1)}
	testerQueued := with(busyA(), func(s *State) {
		s.Now, s.LastEffect, s.LastSeq, s.LastEpisode = 2000, 2, 1, 1
		s.Sessions[0].Entries = []RoleEntry{{Role: "tester", Given: 1}}
		s.Sessions[0].Told = Work{Busy: true, Owes: true, Queued: true}
		s.Tasks = []Task{{ID: taskB, Agent: agentA, Seq: 1, Run: runA, Role: "tester", Entry: 1, Assignment: assignmentAt(1),
			Phase: TaskQueued}}
		s.Owed = []Owed{owedDeliver(taskB, 1, taskB)}
	})
	bothRoles := with(testerQueued, func(s *State) {
		s.Now, s.LastEffect, s.LastSeq, s.LastEpisode = 2100, 3, 2, 2
		s.Sessions[0].Entries = []RoleEntry{{Role: "implementer", Given: 2}, {Role: "tester", Given: 1}}
		s.Tasks = append(s.Tasks, taskAt(taskA, runA, 2, 2))
		s.Owed = []Owed{owedDeliver(taskA, 2, taskA), s.Owed[0]}
	})

	// The block case: a pause blocks agentA while taskA waits behind its turn.
	blockedFacts := readyFacts("implementer", 1)
	blockedFacts.Sendable, blockedFacts.Recipient, blockedFacts.Blocked = false, false, "paused"
	blocked := with(queuedBehindTurn(), func(s *State) {
		s.Now, s.LastEffect = 3000, 3
		s.Sessions[0].Facts = blockedFacts
		s.Owed = nil
	})
	blockedB := with(blocked, func(s *State) {
		s.Now, s.LastSeq = 3100, 2
		s.Sessions[0].Entries = []RoleEntry{{Role: "implementer", Given: 2}}
		s.Tasks = append(s.Tasks, taskAt(taskB, "run-2", 2, 2))
	})
	unblocked := with(blockedB, func(s *State) {
		s.Now, s.LastEffect, s.LastEpisode = 3200, 5, 3
		s.Sessions[0].Facts = readyFacts("implementer", 1)
		s.Owed = []Owed{owedDeliver(taskA, 2, taskA), owedDeliver(taskB, 3, taskB)}
	})

	// The block-words case: a backlog, then a stopped task, blocks agentA while taskA waits.
	blockedBy := func(word string) Facts {
		f := readyFacts("implementer", 1)
		f.Sendable, f.Recipient, f.Blocked = false, false, word
		return f
	}
	backlogged := with(queuedBehindTurn(), func(s *State) {
		s.Now, s.LastEffect = 3000, 3
		s.Sessions[0].Facts = blockedBy(BlockedBacklog)
		s.Owed = nil
	})
	backFromBacklog := with(backlogged, func(s *State) {
		s.Now, s.LastEffect, s.LastEpisode = 3100, 4, 2
		s.Sessions[0].Facts = readyFacts("implementer", 1)
		s.Owed = []Owed{owedDeliver(taskA, 2, taskA)}
	})
	taskStopped := with(backFromBacklog, func(s *State) {
		s.Now, s.LastEffect = 3200, 5
		s.Sessions[0].Facts = blockedBy(BlockedTaskStopped)
		s.Owed = nil
	})

	// The running-unblock case: a pause and a resume while taskA's turn runs.
	runningPaused := with(runningA(), func(s *State) {
		s.Now = 3500
		s.Sessions[0].Facts = blockedFacts
	})
	runningResumed := with(runningPaused, func(s *State) {
		s.Now = 3600
		s.Sessions[0].Facts = readyFacts("implementer", 1)
	})
	runningEnded := with(runningResumed, func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 3700, 9, 3000+hour
		s.Sessions[0].Seen, s.Sessions[0].TurnBy = obs(1, 7), ""
		s.Tasks = nil
	})

	// The two-records case: taskA (entry 1) is prompting when taskB (entry 2) comes and opens its own
	// record; taskA's answer is busy, and taskC (entry 3) supersedes both, so it carries both records.
	const taskC = "outbox-delivery:43"
	secondOpened := with(promptingA(), func(s *State) {
		s.Now, s.LastEffect, s.LastSeq, s.LastEpisode = 2250, 6, 2, 2
		s.Sessions[0].Entries = []RoleEntry{{Role: "implementer", Given: 2}}
		s.Sessions[0].Told = Work{Busy: true, Owes: true, Queued: true}
		s.Tasks = append(s.Tasks, taskAt(taskB, runA, 2, 2))
		s.Owed = append(s.Owed, owedDeliver(taskB, 2, taskB))
	})
	firstBusy := with(secondOpened, func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 2300, 7, hour
		s.Sessions[0].Seen, s.Sessions[0].Activity = obs(1, 5), ActivityTurn
		u := &s.Tasks[0]
		u.Phase, u.Effect, u.Closed, u.Inv = TaskQueued, 0, 1, Invocation{}
		s.Pending = nil
	})
	bothCarried := with(firstBusy, func(s *State) {
		s.Now, s.LastSeq = 2400, 3
		s.Sessions[0].Entries = []RoleEntry{{Role: "implementer", Given: 3}}
		s.Tasks = []Task{taskAt(taskC, runA, 3, 3)}
		s.Owed[0].Carrier, s.Owed[1].Carrier = deliverSubject(agentA, taskC), deliverSubject(agentA, taskC)
	})
	carrierRendering := with(bothCarried, func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 2500, 11, 0
		a := &s.Sessions[0]
		a.Seen, a.Activity, a.Told = obs(1, 6), ActivityIdle, Work{Busy: true, Owes: true}
		u := &s.Tasks[0]
		u.Phase, u.Effect, u.Inv = TaskRendering, 9, Invocation{ID: 1, Launch: 1}
		s.Pending = []Pending{{ID: 9, Kind: EffectRender}}
	})
	carriedTwice := []step{
		{NewTaskReady(2250, readyAt(taskB, runA, 2)), secondOpened, []Effect{openDeliver(5, taskB, 2, core.DeliverBound),
			work(6, agentA, Work{Busy: true, Owes: true, Queued: true})}},
		{NewPromptAnswer(2300, PromptAnswer{Effect: 4, Obs: obs(1, 5), Outcome: AnswerBusy}), firstBusy, []Effect{alarm(7, hour)}},
		{NewTaskReady(2400, readyAt(taskC, runA, 3)), bothCarried, nil},
		{NewTurnEnded(2500, turnOf(obs(1, 6))), carrierRendering, []Effect{progress(8, agentA), render(9, agentA, taskC, 1),
			work(10, agentA, Work{Busy: true, Owes: true}), alarm(11, 0)}},
	}
	carrierPrompting := with(carrierRendering, func(s *State) {
		s.Now, s.LastEffect = 2600, 12
		u := &s.Tasks[0]
		u.Phase, u.Effect, u.Sends = TaskPrompting, 12, 1
		u.Inv.Rendered, u.Inv.Digest, u.Inv.LastSend = true, "d3", 1
		s.Pending = []Pending{{ID: 12, Kind: EffectPrompt}}
	})
	bothClosed := with(carrierPrompting, func(s *State) {
		s.Now, s.LastEffect = 2700, 17
		a := &s.Sessions[0]
		a.Seen, a.Told, a.Entries = obs(1, 7), Work{Quiet: true}, []RoleEntry{{Role: "implementer", Given: 3, Served: 3}}
		s.Tasks, s.Owed, s.Pending = nil, nil, nil
	})
	bothMooted := with(carrierRendering, func(s *State) {
		s.Now, s.LastEffect = 2600, 14
		s.Sessions[0].Told = Work{Quiet: true}
		s.Tasks, s.Owed, s.Pending = nil, nil, nil
	})
	resultC := PromptResult{Agent: agentA, Launch: 1, Obs: obs(1, 7), Task: taskC, Send: 1, AgentInvoked: true, Completed: true}

	// The ownership cases: agentA's task taskA is accepted when agentB, idle, gets a task of the same
	// id; each step after that names agentB and must touch only agentB's task and record.
	recordB := deliverSubject(agentB, taskA)
	deliverB := func(id core.EffectID, kind EffectKind, episode int64) Effect {
		e := Effect{ID: id, Kind: kind}
		switch kind {
		case EffectOpen:
			e.Open = core.Open{Kind: KindDeliver, Subject: recordB, Episode: episode, Owner: owner, WorkLimit: core.DeliverBound}
		case EffectClose:
			e.Close = core.Close{Kind: KindDeliver, Subject: recordB, Episode: episode, Outcome: "started"}
		case EffectMoot:
			e.Moot = core.Moot{Kind: KindDeliver, Subject: recordB, Episode: episode, By: core.ProjectPause}
		}
		return e
	}
	promptB := func(id core.EffectID, send int64) Effect {
		return Effect{ID: id, Kind: EffectPrompt, Prompt: Prompt{Agent: agentB, Launch: 1, Task: taskA, Invocation: 1, Send: send,
			Digest: "dB"}}
	}
	pairStart := with(acceptedA(), func(s *State) { s.Sessions = append(s.Sessions, idle(agentB, "tester", 1)) })
	readyB := TaskReady{Task: taskA, Agent: agentB, Run: runA, Role: "tester", Entry: 1, Assignment: assignment()}
	bRendering := with(pairStart, func(s *State) {
		s.Now, s.LastEffect, s.LastSeq, s.LastEpisode = 2400, 8, 2, 2
		s.Sessions[1].Entries, s.Sessions[1].Told = []RoleEntry{{Role: "tester", Given: 1}}, Work{Busy: true, Owes: true}
		s.Tasks = append(s.Tasks, Task{ID: taskA, Agent: agentB, Seq: 2, Run: runA, Role: "tester", Entry: 1, Assignment: assignment(),
			Phase: TaskRendering, Inv: Invocation{ID: 1, Launch: 1}, Effect: 7})
		s.Owed = append(s.Owed, Owed{Kind: KindDeliver, Subject: recordB, Episode: 2, Carrier: recordB})
		s.Pending = []Pending{{ID: 7, Kind: EffectRender}}
	})
	bPrompting := with(bRendering, func(s *State) {
		s.Now, s.LastEffect = 2410, 9
		u := &s.Tasks[1]
		u.Phase, u.Effect, u.Sends = TaskPrompting, 9, 1
		u.Inv.Rendered, u.Inv.Digest, u.Inv.LastSend = true, "dB", 1
		s.Pending = []Pending{{ID: 9, Kind: EffectPrompt}}
	})
	pairAccepted := with(bPrompting, func(s *State) {
		s.Now = 2420
		s.Sessions[1].Seen = obs(1, 1)
		u := &s.Tasks[1]
		u.Phase, u.Effect, u.Deadline, u.Inv.Accepted = TaskAccepted, 0, 2420+2*minute, true
		s.Pending = nil
	})
	bResultEnded := with(pairAccepted, func(s *State) {
		s.Now, s.LastEffect = 3000, 13
		b := &s.Sessions[1]
		b.Seen, b.Told, b.Entries = obs(1, 2), Work{Quiet: true}, []RoleEntry{{Role: "tester", Given: 1, Served: 1}}
		s.Tasks, s.Owed = s.Tasks[:1], s.Owed[:1]
	})
	bRefusedBusy := with(pairAccepted, func(s *State) {
		s.Now, s.LastEffect = 3000, 10
		b := &s.Sessions[1]
		b.Seen, b.Activity, b.Told = obs(1, 2), ActivityTurn, Work{Busy: true, Owes: true, Queued: true}
		u := &s.Tasks[1]
		u.Phase, u.Closed, u.Inv = TaskQueued, 1, Invocation{}
	})
	bReplayed := with(pairAccepted, func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 3000, 12, 8000
		s.Sessions[1].Seen, s.Sessions[1].Entries = obs(1, 2), []RoleEntry{{Role: "tester", Given: 1, Served: 1}}
		u := &s.Tasks[1]
		u.Phase, u.Started, u.Deadline = TaskRunning, true, 8000
		s.Owed = s.Owed[:1]
	})
	aRunning := with(pairAccepted, func(s *State) {
		s.Now, s.LastEffect = 2500, 11
		a := &s.Sessions[0]
		a.Seen, a.Turn, a.Activity, a.TurnAt, a.LastStep, a.TurnBy = obs(1, 6), 1, ActivityTurn, 2500, 2500, taskA
		a.Entries = []RoleEntry{{Role: "implementer", Given: 1, Served: 1}}
		s.Tasks[0].Phase, s.Tasks[0].Started = TaskRunning, true
		s.Owed = s.Owed[1:]
	})
	bothRunning := with(aRunning, func(s *State) {
		s.Now, s.LastEffect = 2600, 13
		b := &s.Sessions[1]
		b.Seen, b.Turn, b.Activity, b.TurnAt, b.LastStep, b.TurnBy = obs(1, 2), 1, ActivityTurn, 2600, 2600, taskA
		b.Entries = []RoleEntry{{Role: "tester", Given: 1, Served: 1}}
		s.Tasks[1].Phase, s.Tasks[1].Started = TaskRunning, true
		s.Owed = nil
	})
	bTurnEnded := with(bothRunning, func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 3000, 15, 8000
		b := &s.Sessions[1]
		b.Seen, b.Activity, b.TurnBy = obs(1, 3), ActivityIdle, ""
		s.Tasks[1].Deadline = 8000
	})
	bResent := with(pairAccepted, func(s *State) {
		s.Now, s.LastEffect = 3000, 10
		u := &s.Tasks[1]
		u.Phase, u.Effect, u.Sends, u.Inv.LastSend = TaskPrompting, 10, 2, 2
		s.Pending = []Pending{{ID: 10, Kind: EffectPrompt}}
	})
	pausedB := readyFacts("tester", 1)
	pausedB.Sendable, pausedB.Recipient, pausedB.Blocked = false, false, BlockedPaused
	bPaused := with(pairAccepted, func(s *State) {
		s.Now, s.LastEffect = 3000, 10
		s.Sessions[1].Facts = pausedB
		s.Owed = s.Owed[:1]
	})

	// The other relaunch orientation: agentA, not sendable, holds the id agentB's relaunch record
	// takes, and agentA sorts first.
	relaunchB := "relaunch:" + agentB + ":2"
	holdingA := idle(agentA, "implementer", 1)
	holdingA.Facts.Sendable, holdingA.Told = false, Work{Owes: true, Queued: true, Quiet: true}
	diedB := Session{Agent: agentB, Known: true, Facts: readyFacts("tester", 2), Launch: 1, Activity: ActivityUnknown,
		EndToTell: "died", Told: Work{Busy: true}}
	relaunchBStart := State{Now: 4000, LastEffect: 5, LastSeq: 1, LastEpisode: 1, Sessions: []Session{holdingA, diedB},
		Tasks: []Task{{ID: relaunchB, Agent: agentA, Seq: 1, Phase: TaskQueued}}, Owed: []Owed{owedDeliver(relaunchB, 1, relaunchB)}}
	relaunchBRendering := with(relaunchBStart, func(s *State) {
		s.LastEffect, s.LastSeq, s.LastEpisode = 8, 2, 2
		b := &s.Sessions[1]
		b.Launch, b.Up, b.Activity, b.Told = 2, true, ActivityIdle, Work{Busy: true, Owes: true}
		s.Tasks = append(s.Tasks, Task{ID: relaunchB, Agent: agentB, Seq: 2, Phase: TaskRendering, Inv: Invocation{ID: 1, Launch: 2},
			Effect: 7})
		subject := deliverSubject(agentB, relaunchB)
		s.Owed = append(s.Owed, Owed{Kind: KindDeliver, Subject: subject, Episode: 2, Carrier: subject})
		s.Pending = []Pending{{ID: 7, Kind: EffectRender}}
	})

	// The shared-id case: agentB's task, waiting for agentB's launch, has the id agentA's relaunch
	// record takes when agentA's launch 2 comes up.
	const sharedID = "relaunch:" + agentA + ":2"
	ownB := deliverSubject(agentB, sharedID)
	diedA := Session{Agent: agentA, Known: true, Facts: readyFacts("implementer", 2), Launch: 1, Activity: ActivityUnknown,
		EndToTell: "died", Told: Work{Busy: true}}
	waitingB := Session{Agent: agentB, Known: true, Facts: readyFacts("tester", 1), Activity: ActivityUnknown,
		Told: Work{Busy: true, Owes: true, Queued: true}}
	waitingB.Facts.Sendable = false
	sharedStart := State{Now: 4000, LastEffect: 5, LastSeq: 1, LastEpisode: 1, Sessions: []Session{diedA, waitingB},
		Tasks: []Task{{ID: sharedID, Agent: agentB, Seq: 1, Phase: TaskQueued}},
		Owed:  []Owed{{Kind: KindDeliver, Subject: ownB, Episode: 1, Carrier: ownB}}}
	sharedRendering := with(sharedStart, func(s *State) {
		s.LastEffect, s.LastSeq, s.LastEpisode = 8, 2, 2
		a := &s.Sessions[0]
		a.Launch, a.Up, a.Activity, a.Told = 2, true, ActivityIdle, Work{Busy: true, Owes: true}
		s.Tasks = []Task{{ID: sharedID, Agent: agentA, Seq: 2, Phase: TaskRendering, Inv: Invocation{ID: 1, Launch: 2}, Effect: 7},
			s.Tasks[0]}
		s.Owed = []Owed{owedDeliver(sharedID, 2, sharedID), s.Owed[0]}
		s.Pending = []Pending{{ID: 7, Kind: EffectRender}}
	})
	sharedPrompting := with(sharedRendering, func(s *State) {
		s.Now, s.LastEffect = 4100, 9
		u := &s.Tasks[0]
		u.Phase, u.Effect, u.Sends = TaskPrompting, 9, 1
		u.Inv.Rendered, u.Inv.Digest, u.Inv.LastSend = true, "r1", 1
		s.Pending = []Pending{{ID: 9, Kind: EffectPrompt}}
	})
	sharedAccepted := with(sharedPrompting, func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 4200, 10, 4200+2*minute
		s.Sessions[0].Seen = obs(1, 1)
		u := &s.Tasks[0]
		u.Phase, u.Effect, u.Deadline, u.Inv.Accepted = TaskAccepted, 0, 4200+2*minute, true
		s.Pending = nil
	})
	sharedStarted := with(sharedAccepted, func(s *State) {
		s.Now, s.LastEffect = 4300, 12
		a := &s.Sessions[0]
		a.Seen, a.Turn, a.Activity, a.TurnAt, a.LastStep, a.TurnBy, a.EndToTell = obs(1, 2), 1, ActivityTurn, 4300, 4300, sharedID, ""
		u := &s.Tasks[0]
		u.Phase, u.Started = TaskRunning, true
		s.Owed = s.Owed[1:]
	})

	// The ended-launch case: taskA's invocation was sent once on launch 1 and waits behind a turn.
	sentOnce := with(queuedBehindTurn(), func(s *State) {
		s.LastEffect = 5
		u := &s.Tasks[0]
		u.Sends, u.Inv = 1, Invocation{ID: 1, LastSend: 1, Launch: 1, Rendered: true, Digest: "d1"}
	})
	launchEnded := with(sentOnce, func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 4000, 6, 0
		a := &s.Sessions[0]
		a.Up, a.Activity = false, ActivityUnknown
		a.EndToTell = "stopped" // the down names no cause: its launch ended, told as stopped
		u := &s.Tasks[0]
		u.Closed, u.Inv = 1, Invocation{}
	})
	launch2Up := with(launchEnded, func(s *State) {
		s.Now, s.LastEffect = 5000, 7
		a := &s.Sessions[0]
		a.Launch, a.Up, a.Activity, a.Turn, a.Told = 2, true, ActivityIdle, 0, Work{Owes: true, Queued: true, Quiet: true}
	})
	launch2Rendering := with(launch2Up, func(s *State) {
		s.LastEffect = 9
		a := &s.Sessions[0]
		a.Facts, a.Told = readyFacts("implementer", 2), Work{Busy: true, Owes: true}
		u := &s.Tasks[0]
		u.Phase, u.Effect, u.Inv = TaskRendering, 8, Invocation{ID: 2, LastSend: 1, Launch: 2}
		s.Pending = []Pending{{ID: 8, Kind: EffectRender}}
	})

	// The unknown-agent case: a task comes for an agent the sessions core has told nothing of.
	unknownQueued := State{Now: 2000, LastEffect: 1, LastSeq: 1,
		Sessions: []Session{{Agent: agentA, Activity: ActivityUnknown, Entries: []RoleEntry{{Role: "implementer", Given: 1}},
			Told: Work{Busy: true, Owes: true, Queued: true}}},
		Tasks: []Task{queuedA()}}
	booting := Facts{Launch: 1, Recipient: true, Owner: owner, Owners: []string{owner}, Role: "implementer"}
	unknownKnown := with(unknownQueued, func(s *State) {
		s.Now, s.LastEffect, s.LastEpisode = 2100, 2, 1
		s.Sessions[0].Known, s.Sessions[0].Facts = true, booting
		s.Owed = []Owed{owedDeliver(taskA, 1, taskA)}
	})

	return []sequence{
		{
			name:    "a later entry of the same run and role supersedes a queued task and takes over its open deliver record",
			control: "a superseding task opens an obligation of its own and the superseded task's stays open",
			start:   busyA(),
			steps: []step{
				{NewTaskReady(2000, readyA()), queuedBehindTurn(), queuedBehindTurnEffects()},
				{NewTaskReady(2100, readyAt(taskB, runA, 2)), superseded, nil},
				{NewTurnEnded(3000, turnOf(obs(1, 1))), supersederRendering, []Effect{progress(3, agentA), render(4, agentA, taskB, 1),
					work(5, agentA, Work{Busy: true, Owes: true}), alarm(6, 0)}},
				{NewRendered(3100, Rendered{Effect: 4, Digest: "dB"}), supersederPrompting, []Effect{
					{ID: 7, Kind: EffectPrompt, Prompt: Prompt{Agent: agentA, Launch: 1, Task: taskB, Invocation: 1, Send: 1, Digest: "dB"}}}},
				{NewPromptResult(3200, resultB), supersederEnded, []Effect{closeDeliver(8, taskA, 1), started(9, agentA, taskB, 1),
					ended(10, agentA, taskB, 1, true, assignmentAt(2)), work(11, agentA, Work{Quiet: true})}},
			},
		},
		{
			name:    "a resend for a waiting agent is ignored, and a ready task for it ends its wait",
			control: "a ready task for a waiting agent leaves its wait standing; or a resend for a waiting agent is taken",
			start:   waitingA,
			steps: []step{
				{NewTaskReady(2000, resend), with(waitingA, func(s *State) { s.Now = 2000 }), nil},
				{NewTaskReady(2100, readyA()), waitEndedRendering, []Effect{waitEnded(1, agentA, taskA),
					openDeliver(2, taskA, 1, core.DeliverBound), render(3, agentA, taskA, 1), work(4, agentA, Work{Busy: true, Owes: true})}},
			},
		},
		{
			name: "an entry already given is ignored unless resent, and a news-only task is ignored beside another task " +
				"and superseded by a later one",
			control: "the given entry is not read, so an entry the agent was already given is queued again",
			start:   given2,
			steps: []step{
				{NewTaskReady(2000, readyA()), with(given2, func(s *State) { s.Now = 2000 }), nil},
				{NewTaskReady(2100, news("news:1")), newsQueued, []Effect{openDeliver(1, "news:1", 1, core.DeliverBound),
					work(2, agentA, Work{Busy: true, Owes: true, Queued: true})}},
				{NewTaskReady(2200, readyAt(taskB, runA, 3)), newsSuperseded, nil},
				{NewTaskReady(2300, news("news:2")), with(newsSuperseded, func(s *State) { s.Now = 2300 }), nil},
				{NewTaskReady(2400, resend), resendTaken, []Effect{openDeliver(3, taskA, 2, core.DeliverBound)}},
			},
		},
		{
			name:    "a later entry of another role supersedes nothing, and each role keeps its own given entry, in role order",
			control: "an agent's role entries are appended rather than kept in role order",
			start:   busyA(),
			steps: []step{
				{NewTaskReady(2000, testerReady), testerQueued, []Effect{openDeliver(1, taskB, 1, core.DeliverBound),
					work(2, agentA, Work{Busy: true, Owes: true, Queued: true})}},
				{NewTaskReady(2100, readyAt(taskA, runA, 2)), bothRoles, []Effect{openDeliver(3, taskA, 2, core.DeliverBound)}},
			},
		},
		{
			name:    "a block moots the agent's deliver obligations, and an unblock opens new episodes for its waiting tasks",
			control: "an unblock opens nothing, so a paused agent's tasks are owed to no one after the resume",
			start:   queuedBehindTurn(),
			steps: []step{
				{NewFacts(3000, agentA, blockedFacts), blocked, []Effect{mootDeliver(3, taskA, 1, core.ProjectPause)}},
				{NewTaskReady(3100, readyAt(taskB, "run-2", 2)), blockedB, nil},
				{NewFacts(3200, agentA, readyFacts("implementer", 1)), unblocked, []Effect{openDeliver(4, taskA, 2, core.DeliverBound),
					openDeliver(5, taskB, 3, core.DeliverBound)}},
			},
		},
		{
			name:    "a backlog block moots the agent's deliver records by backlog, and a stopped task's block by task_stopped",
			control: "a block moots by one word whatever blocked the agent",
			start:   queuedBehindTurn(),
			steps: []step{
				{NewFacts(3000, agentA, blockedBy(BlockedBacklog)), backlogged, []Effect{mootDeliver(3, taskA, 1, core.Backlog)}},
				{NewFacts(3100, agentA, readyFacts("implementer", 1)), backFromBacklog, []Effect{openDeliver(4, taskA, 2, core.DeliverBound)}},
				{NewFacts(3200, agentA, blockedBy(BlockedTaskStopped)), taskStopped, []Effect{mootDeliver(5, taskA, 2, core.TaskStopped)}},
			},
		},
		{
			name:    "an unblock opens no deliver record for a task whose turn runs, and its result has nothing to close",
			control: "an unblock opens a record for a running task too, which the result never closes",
			start:   runningA(),
			steps: []step{
				{NewFacts(3500, agentA, blockedFacts), runningPaused, nil},
				{NewFacts(3600, agentA, readyFacts("implementer", 1)), runningResumed, nil},
				{NewPromptResult(3700, ran(1, obs(1, 7))), runningEnded, []Effect{ended(8, agentA, taskA, 1, true, assignment()),
					alarm(9, 3000+hour)}},
			},
		},
		{
			name: "an agent's relaunch record whose id another agent's waiting task has opens and closes only its own " +
				"deliver record",
			control: "a record's carrier is matched by task id alone, so agentA's start closes agentB's record",
			start:   sharedStart,
			steps: []step{
				{NewUp(4000, Up{Agent: agentA, Launch: 2}), sharedRendering, []Effect{openDeliver(6, sharedID, 2, core.DeliverBound),
					render(7, agentA, sharedID, 1), work(8, agentA, Work{Busy: true, Owes: true})}},
				{NewRendered(4100, Rendered{Effect: 7, Digest: "r1"}), sharedPrompting, []Effect{{ID: 9, Kind: EffectPrompt,
					Prompt: Prompt{Agent: agentA, Launch: 2, Task: sharedID, Invocation: 1, Send: 1, Digest: "r1", EndToTell: "died"}}}},
				{NewPromptAnswer(4200, PromptAnswer{Effect: 9, Obs: obs(1, 1), Outcome: AnswerAccepted}), sharedAccepted,
					[]Effect{alarm(10, 4200+2*minute)}},
				{NewTurnStarted(4300, Turn{Agent: agentA, Launch: 2, Obs: obs(1, 2)}), sharedStarted, []Effect{
					closeDeliver(11, sharedID, 2), started(12, agentA, sharedID, 1)}},
			},
		},
		{
			name: "a task of agentB with the id of agentA's accepted task is added and owed on its own, and goes through " +
				"its own render and prompt to acceptance",
			control: "task_ready finds a held id or the task it just added by id alone, so agentB's task is dropped or opens " +
				"no record",
			start: pairStart,
			steps: []step{
				{NewTaskReady(2400, readyB), bRendering, []Effect{deliverB(6, EffectOpen, 2), render(7, agentB, taskA, 1),
					work(8, agentB, Work{Busy: true, Owes: true})}},
				{NewRendered(2410, Rendered{Effect: 7, Digest: "dB"}), bPrompting, []Effect{promptB(9, 1)}},
				{NewPromptAnswer(2420, PromptAnswer{Effect: 9, Obs: obs(1, 1), Outcome: AnswerAccepted}), pairAccepted, nil},
			},
		},
		{
			name:    "agentB's result for a task id agentA also holds ends agentB's task only",
			control: "prompt_result finds its task by id alone, so it ends agentA's task",
			start:   pairAccepted,
			steps: []step{
				{NewPromptResult(3000, PromptResult{Agent: agentB, Launch: 1, Obs: obs(1, 2), Task: taskA, Send: 1, AgentInvoked: true,
					Completed: true}), bResultEnded, []Effect{deliverB(10, EffectClose, 2), started(11, agentB, taskA, 1),
					ended(12, agentB, taskA, 1, true, assignment()), work(13, agentB, Work{Quiet: true})}},
			},
		},
		{
			name:    "agentB's late busy refusal for a task id agentA also holds requeues agentB's task only",
			control: "late_refusal finds its task by id alone, so it requeues agentA's task",
			start:   pairAccepted,
			steps: []step{
				{NewLateRefusal(3000, LateRefusal{Agent: agentB, Launch: 1, Obs: obs(1, 2), Task: taskA, Send: 1, Code: "session_busy"}),
					bRefusedBusy, []Effect{work(10, agentB, Work{Busy: true, Owes: true, Queued: true})}},
			},
		},
		{
			name:    "agentB's replayed start for a task id agentA also holds confirms agentB's task only",
			control: "the replayed start finds its task by id alone, so it confirms agentA's task",
			start:   pairAccepted,
			steps: []step{
				{NewTurnStarted(3000, Turn{Agent: agentB, Launch: 1, Obs: obs(1, 2), Replay: true, Task: taskA}), bReplayed, []Effect{
					deliverB(10, EffectClose, 2), started(11, agentB, taskA, 1), alarm(12, 8000)}},
			},
		},
		{
			name:    "the end of agentB's turn arms the result bound of agentB's task, not agentA's of the same id",
			control: "turn_ended finds the turn's task by id alone, so it arms agentA's task while agentA's turn runs",
			start:   pairAccepted,
			steps: []step{
				{NewTurnStarted(2500, Turn{Agent: agentA, Launch: 1, Obs: obs(1, 6)}), aRunning, []Effect{
					closeDeliver(10, taskA, 1), started(11, agentA, taskA, 1)}},
				{NewTurnStarted(2600, Turn{Agent: agentB, Launch: 1, Obs: obs(1, 2)}), bothRunning, []Effect{
					deliverB(12, EffectClose, 2), started(13, agentB, taskA, 1)}},
				{NewTurnEnded(3000, Turn{Agent: agentB, Launch: 1, Obs: obs(1, 3)}), bTurnEnded, []Effect{progress(14, agentB),
					alarm(15, 8000)}},
			},
		},
		{
			name:    "agentB's deliver work point sends agentB's task again, not agentA's of the same id",
			control: "a record's carrier is resolved by task id alone, so the work point requeues agentA's task",
			start:   pairAccepted,
			steps: []step{
				{NewWorkPoint(3000, KindDeliver, recordB, 2), bResent, []Effect{promptB(10, 2)}},
			},
		},
		{
			name:    "a pause of agentB moots agentB's record of a task id agentA also holds, and not agentA's",
			control: "a record's carrier is resolved by task id alone, so agentB's block finds no record of its own",
			start:   pairAccepted,
			steps: []step{
				{NewFacts(3000, agentB, pausedB), bPaused, []Effect{deliverB(10, EffectMoot, 2)}},
			},
		},
		{
			name:    "agentB's relaunch record whose id agentA's waiting task has, with agentA first in order, opens its own record",
			control: "the relaunch record finds the task it just added by id alone, so it finds agentA's and opens nothing",
			start:   relaunchBStart,
			steps: []step{
				{NewUp(4000, Up{Agent: agentB, Launch: 2}), relaunchBRendering, []Effect{
					{ID: 6, Kind: EffectOpen, Open: core.Open{Kind: KindDeliver, Subject: deliverSubject(agentB, relaunchB), Episode: 2,
						Owner: owner, WorkLimit: core.DeliverBound}},
					render(7, agentB, relaunchB, 1), work(8, agentB, Work{Busy: true, Owes: true})}},
			},
		},
		{
			name:    "the start of a task that superseded two waiting tasks closes both deliver records it carries, in record order",
			control: "confirm closes only the first record its task carries",
			start:   promptingA(),
			steps: append(append([]step{}, carriedTwice...),
				step{NewRendered(2600, Rendered{Effect: 9, Digest: "d3"}), carrierPrompting, []Effect{{ID: 12, Kind: EffectPrompt,
					Prompt: Prompt{Agent: agentA, Launch: 1, Task: taskC, Invocation: 1, Send: 1, Digest: "d3"}}}},
				step{NewPromptResult(2700, resultC), bothClosed, []Effect{closeDeliver(13, taskA, 1), closeDeliver(14, taskB, 2),
					started(15, agentA, taskC, 1), ended(16, agentA, taskC, 1, true, assignmentAt(3)), work(17, agentA, Work{Quiet: true})}}),
		},
		{
			name:    "a render with nothing left to say for a task that carries two deliver records moots both, in record order",
			control: "a render with nothing to say moots only the first record its task carries",
			start:   promptingA(),
			steps: append(append([]step{}, carriedTwice...),
				step{NewRendered(2600, Rendered{Effect: 9, Nothing: true}), bothMooted, []Effect{
					mootDeliver(12, taskA, 1, core.NothingToTell), mootDeliver(13, taskB, 2, core.NothingToTell),
					work(14, agentA, Work{Quiet: true})}}),
		},
		{
			name:    "a down closes the open invocation of a queued task on the launch it ends, and the next launch renders a new one",
			control: "a down closes only the invocations of tasks beyond the queue, so the next launch sends under the dead launch's invocation",
			start:   sentOnce,
			steps: []step{
				{NewDown(4000, Down{Agent: agentA, Launch: 1}), launchEnded, []Effect{alarm(6, 0)}},
				{NewUp(5000, Up{Agent: agentA, Launch: 2}), launch2Up, []Effect{work(7, agentA, Work{Owes: true, Queued: true, Quiet: true})}},
				{NewFacts(5000, agentA, readyFacts("implementer", 2)), launch2Rendering, []Effect{render(8, agentA, taskA, 2),
					work(9, agentA, Work{Busy: true, Owes: true})}},
			},
		},
		{
			name:    "a task for an agent the core has no facts of opens its wait at the agent's first facts, on the start bound",
			control: "a wait opens before the agent's first facts, owed by no owner the core knows",
			start:   State{Now: 1000},
			steps: []step{
				{NewTaskReady(2000, readyA()), unknownQueued, []Effect{work(1, agentA, Work{Busy: true, Owes: true, Queued: true})}},
				{NewFacts(2100, agentA, booting), unknownKnown, []Effect{openDeliver(2, taskA, 1, core.StartBound)}},
			},
		},
	}
}
