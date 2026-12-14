package delivery

import "github.com/sjawhar/legion/daemon/internal/core"

func downNeverCuts(step stepper) stepper {
	return func(l Limits, s State, e Event) (State, []Effect) {
		e.Down.Cut = false
		return step(l, s, e)
	}
}

func invalidate(id core.EffectID, agent, task string, invocation int64) Effect {
	return Effect{ID: id, Kind: EffectInvalidateWork, Task: TaskInvocation{Agent: agent, Task: task, Invocation: invocation}}
}

func prepare(id core.EffectID, agent string, launch int64, task string, invocation int64) Effect {
	return Effect{ID: id, Kind: EffectPrepare, Prepare: Prepare{Agent: agent, Launch: launch, Task: task, Invocation: invocation}}
}

func replace(id core.EffectID, agent string, launch int64, reason string) Effect {
	return Effect{ID: id, Kind: EffectReplace, Replace: ReplaceAsked{Agent: agent, Launch: launch, When: "now", Reason: reason}}
}

func fail(id core.EffectID, agent string, launch int64, cause string) Effect {
	return Effect{ID: id, Kind: EffectFail, Fail: Fail{Agent: agent, Launch: launch, Cause: cause}}
}

// overloaded is a provider error of send of launch: the provider will answer the same request.
func overloaded(launch, send int64, o Obs) PromptResult {
	return PromptResult{Agent: agentA, Launch: launch, Obs: o, Task: taskA, Send: send, AgentInvoked: true, Failed: true,
		HTTPStatus: 529, Code: "overloaded"}
}

// runningA is acceptedA once its turn started at 3000 at frame 6: the task confirmed (effects 6, 7).
func runningA() State {
	return with(acceptedA(), func(s *State) {
		s.Now, s.LastEffect = 3000, 7
		a := &s.Sessions[0]
		a.Seen, a.Turn, a.Activity, a.TurnAt, a.LastStep, a.TurnBy = obs(1, 6), 1, ActivityTurn, 3000, 3000, taskA
		a.Entries = []RoleEntry{{Role: "implementer", Given: 1, Served: 1}}
		u := &s.Tasks[0]
		u.Phase, u.Started = TaskRunning, true
		s.Owed = nil
	})
}

// startAtAssignment is a task's assignment whose send starts its working copy at the issue's branch.
func startAtAssignment() Assignment {
	a := assignment()
	a.StartAt = true
	return a
}

// preparingA is renderingA for a task that starts its working copy at the issue's branch, once its
// render answered d1 at 2200: the start at the branch in flight (effect 4).
func preparingA() State {
	return with(renderingA(), func(s *State) {
		s.Now, s.LastEffect = 2200, 4
		u := &s.Tasks[0]
		u.Assignment = startAtAssignment()
		u.Phase, u.Effect, u.Inv.Rendered, u.Inv.Digest = TaskPreparing, 4, true, "d1"
		s.Pending = []Pending{{ID: 4, Kind: EffectPrepare}}
	})
}

func requeues() []sequence {
	// The death case: runningA's launch 1 ends at 4000 and launch 2 comes up at 5000.
	died := with(runningA(), func(s *State) {
		s.Now, s.LastEffect, s.LastEpisode = 4000, 10, 2
		a := &s.Sessions[0]
		a.Up, a.Activity, a.TurnBy, a.EndToTell = false, ActivityUnknown, "", "died"
		a.Told = Work{Busy: true, Owes: true, Queued: true}
		u := &s.Tasks[0]
		u.Interrupted, u.Closed, u.Inv, u.Phase = true, 1, Invocation{}, TaskQueued
		s.Owed = []Owed{{Kind: KindDeliver, Subject: taskA, Episode: 2, Carrier: taskA}}
	})
	up2 := with(died, func(s *State) {
		s.Now, s.LastEffect = 5000, 11
		a := &s.Sessions[0]
		a.Launch, a.Up, a.Activity, a.Turn, a.Seen = 2, true, ActivityIdle, 0, Obs{}
		a.Told = Work{Owes: true, Queued: true, Quiet: true}
	})
	rendering2 := with(up2, func(s *State) {
		s.LastEffect = 13
		a := &s.Sessions[0]
		a.Facts, a.Told = readyFacts("implementer", 2), Work{Busy: true, Owes: true}
		u := &s.Tasks[0]
		u.Phase, u.Effect, u.Inv = TaskRendering, 12, Invocation{ID: 2, LastSend: 1, Launch: 2}
		s.Pending = []Pending{{ID: 12, Kind: EffectRender}}
	})
	prompting2 := with(rendering2, func(s *State) {
		s.Now, s.LastEffect = 5100, 14
		u := &s.Tasks[0]
		u.Phase, u.Effect, u.Sends = TaskPrompting, 14, 2
		u.Inv.Rendered, u.Inv.Digest, u.Inv.LastSend = true, "d2", 2
		s.Pending = []Pending{{ID: 14, Kind: EffectPrompt}}
	})
	accepted2 := with(prompting2, func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 5300, 15, 5300+2*minute
		s.Sessions[0].Seen = obs(1, 2)
		u := &s.Tasks[0]
		u.Phase, u.Effect, u.Deadline, u.Inv.Accepted = TaskAccepted, 0, 5300+2*minute, true
		s.Pending = nil
	})
	retried2 := with(accepted2, func(s *State) {
		s.Now, s.LastEffect, s.LastEpisode, s.Alarm = 6000, 19, 3, 36_000
		a := &s.Sessions[0]
		a.Seen, a.EndToTell, a.Told = obs(1, 3), "", Work{Owes: true, Quiet: true}
		u := &s.Tasks[0]
		u.Closed, u.Inv, u.Phase, u.ProviderErrors, u.SendAt, u.Note = 2, Invocation{}, TaskQueued, 1, 36_000, "overloaded:529"
		s.Owed = []Owed{{Kind: KindDeliver, Subject: taskA, Episode: 3, Carrier: taskA}}
	})
	promptA2 := promptA(14, 2, 2, 2, "d2")
	promptA2.Prompt.Interrupted, promptA2.Prompt.EndToTell = true, "died"

	// The provider-error case: runningA's result is a provider error at 4000.
	errored := with(runningA(), func(s *State) {
		s.Now, s.LastEffect, s.LastEpisode, s.Alarm = 4000, 9, 2, 34_000
		a := &s.Sessions[0]
		a.Seen, a.TurnBy = obs(1, 7), ""
		u := &s.Tasks[0]
		u.Closed, u.Inv, u.Phase, u.ProviderErrors, u.SendAt, u.Note = 1, Invocation{}, TaskQueued, 1, 34_000, "overloaded:529"
		s.Owed = []Owed{{Kind: KindDeliver, Subject: taskA, Episode: 2, Carrier: taskA}}
	})
	erroredIdle := with(errored, func(s *State) {
		s.Now, s.LastEffect = 5000, 11
		a := &s.Sessions[0]
		a.Seen, a.Activity, a.Told = obs(1, 8), ActivityIdle, Work{Owes: true, Quiet: true}
	})
	retryRendering := with(erroredIdle, func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 34_000, 14, 2300+2*minute
		s.Sessions[0].Told = Work{Busy: true, Owes: true}
		u := &s.Tasks[0]
		u.Phase, u.Effect, u.Inv = TaskRendering, 12, Invocation{ID: 2, LastSend: 1, Launch: 1}
		s.Pending = []Pending{{ID: 12, Kind: EffectRender}}
	})
	retryPrompting := with(retryRendering, func(s *State) {
		s.Now, s.LastEffect = 34_100, 15
		u := &s.Tasks[0]
		u.Phase, u.Effect, u.Sends = TaskPrompting, 15, 2
		u.Inv.Rendered, u.Inv.Digest, u.Inv.LastSend = true, "d2", 2
		s.Pending = []Pending{{ID: 15, Kind: EffectPrompt}}
	})
	retryAccepted := with(retryPrompting, func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 34_200, 16, 34_200+2*minute
		s.Sessions[0].Seen = obs(1, 9)
		u := &s.Tasks[0]
		u.Phase, u.Effect, u.Deadline, u.Inv.Accepted = TaskAccepted, 0, 34_200+2*minute, true
		s.Pending = nil
	})
	retryStarted := with(retryAccepted, func(s *State) {
		s.Now, s.LastEffect = 35_000, 17
		a := &s.Sessions[0]
		a.Seen, a.Turn, a.Activity, a.TurnAt, a.LastStep, a.TurnBy = obs(1, 10), 2, ActivityTurn, 35_000, 35_000, taskA
		s.Tasks[0].Phase = TaskRunning
		s.Owed = nil
	})
	retryPrompt := promptA(15, 1, 2, 2, "d2")
	retryPrompt.Prompt.Note = "overloaded:529"

	// The once-per-invocation case: a task that starts its working copy at the issue's branch.
	readyStartAt := readyA()
	readyStartAt.Assignment = startAtAssignment()
	renderingStartAt := with(renderingA(), func(s *State) { s.Tasks[0].Assignment = startAtAssignment() })
	preparing := preparingA()
	prepared := with(preparing, func(s *State) {
		s.Now, s.LastEffect = 2300, 5
		s.Sessions[0].Seen = obs(1, 2)
		u := &s.Tasks[0]
		u.Phase, u.Effect, u.Sends, u.Inv.Prepared, u.Inv.LastSend = TaskPrompting, 5, 1, true, 1
		s.Pending = []Pending{{ID: 5, Kind: EffectPrompt}}
	})
	lost := with(prepared, func(s *State) {
		s.Now, s.LastEffect = 2400, 7
		a := &s.Sessions[0]
		a.Activity, a.Asked, a.Told = ActivityUnknown, 6, Work{Busy: true, Owes: true, Queued: true}
		u := &s.Tasks[0]
		u.Phase, u.Effect = TaskQueued, 0
		s.Pending = []Pending{{ID: 6, Kind: EffectAskState}}
	})
	sentAgain := with(lost, func(s *State) {
		s.Now, s.LastEffect = 2500, 9
		a := &s.Sessions[0]
		a.Activity, a.Asked, a.Seen, a.Told = ActivityIdle, 0, obs(1, 3), Work{Busy: true, Owes: true}
		u := &s.Tasks[0]
		u.Phase, u.Effect, u.Sends, u.Inv.LastSend = TaskPrompting, 8, 2, 2
		s.Pending = []Pending{{ID: 8, Kind: EffectPrompt}}
	})

	// The relaunch record's case: agentA's launch 1 dies holding nothing.
	const relaunch = "relaunch:" + agentA + ":2"
	diedIdle := with(idleA(), func(s *State) {
		s.Now, s.LastEffect = 2000, 1
		a := &s.Sessions[0]
		a.Up, a.Activity, a.EndToTell, a.Told = false, ActivityUnknown, "died", Work{Busy: true}
	})
	recordOwed := with(diedIdle, func(s *State) {
		s.Now, s.LastEffect, s.LastSeq, s.LastEpisode = 3000, 3, 1, 1
		a := &s.Sessions[0]
		a.Launch, a.Up, a.Activity, a.Told = 2, true, ActivityIdle, Work{Owes: true, Queued: true, Quiet: true}
		s.Tasks = []Task{{ID: relaunch, Agent: agentA, Seq: 1, Phase: TaskQueued}}
		s.Owed = []Owed{{Kind: KindDeliver, Subject: relaunch, Episode: 1, Carrier: relaunch}}
	})
	recordRendering := with(recordOwed, func(s *State) {
		s.LastEffect = 5
		a := &s.Sessions[0]
		a.Facts, a.Told = readyFacts("implementer", 2), Work{Busy: true, Owes: true}
		u := &s.Tasks[0]
		u.Phase, u.Effect, u.Inv = TaskRendering, 4, Invocation{ID: 1, Launch: 2}
		s.Pending = []Pending{{ID: 4, Kind: EffectRender}}
	})
	recordPrompting := with(recordRendering, func(s *State) {
		s.Now, s.LastEffect = 3100, 6
		u := &s.Tasks[0]
		u.Phase, u.Effect, u.Sends = TaskPrompting, 6, 1
		u.Inv.Rendered, u.Inv.Digest, u.Inv.LastSend = true, "r1", 1
		s.Pending = []Pending{{ID: 6, Kind: EffectPrompt}}
	})
	recordAccepted := with(recordPrompting, func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 3200, 7, 3200+2*minute
		s.Sessions[0].Seen = obs(1, 2)
		u := &s.Tasks[0]
		u.Phase, u.Effect, u.Deadline, u.Inv.Accepted = TaskAccepted, 0, 3200+2*minute, true
		s.Pending = nil
	})
	recordStarted := with(recordAccepted, func(s *State) {
		s.Now, s.LastEffect = 3300, 9
		a := &s.Sessions[0]
		a.Seen, a.Turn, a.Activity, a.TurnAt, a.LastStep, a.TurnBy, a.EndToTell = obs(1, 3), 1, ActivityTurn, 3300, 3300, relaunch, ""
		u := &s.Tasks[0]
		u.Phase, u.Started = TaskRunning, true
		s.Owed = nil
	})
	recordPrompt := Effect{ID: 6, Kind: EffectPrompt, Prompt: Prompt{Agent: agentA, Launch: 2, Task: relaunch, Invocation: 1, Send: 1,
		Digest: "r1", EndToTell: "died"}}

	// The charge cases.
	nearLimit := with(acceptedA(), func(s *State) { s.Sessions[0].PromptFailures = 2 })
	replaced := with(resentA(), func(s *State) {
		s.LastEffect = 8
		a := &s.Sessions[0]
		a.PromptFailures, a.PromptRetires = 0, 1
		s.Tasks[0].Effect = 7
		s.Pending = []Pending{{ID: 7, Kind: EffectPrompt}}
	})
	lastRetire := with(promptingA(), func(s *State) {
		s.Sessions[0].PromptFailures, s.Sessions[0].PromptRetires = 2, 1
	})
	failed := with(lastRetire, func(s *State) {
		s.Now, s.LastEffect = 2300, 6
		a := &s.Sessions[0]
		a.Seen, a.PromptFailures, a.PromptRetires = obs(1, 5), 0, 2
		u := &s.Tasks[0]
		u.Closed, u.Inv, u.Phase, u.Effect = 1, Invocation{ID: 2, LastSend: 1, Launch: 1}, TaskRendering, 6
		s.Pending = []Pending{{ID: 6, Kind: EffectRender}}
	})

	// The busy cases.
	busyAnswered := with(promptingA(), func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 2300, 6, hour
		a := &s.Sessions[0]
		a.Seen, a.Activity, a.Told = obs(1, 6), ActivityTurn, Work{Busy: true, Owes: true, Queued: true}
		u := &s.Tasks[0]
		u.Closed, u.Inv, u.Phase, u.Effect = 1, Invocation{}, TaskQueued, 0
		s.Pending = nil
	})
	busyTurnEnded := with(busyAnswered, func(s *State) {
		s.Now, s.LastEffect, s.Alarm = 3000, 10, 0
		a := &s.Sessions[0]
		a.Seen, a.Activity, a.Told = obs(1, 7), ActivityIdle, Work{Busy: true, Owes: true}
		u := &s.Tasks[0]
		u.Phase, u.Effect, u.Inv = TaskRendering, 8, Invocation{ID: 2, LastSend: 1, Launch: 1}
		s.Pending = []Pending{{ID: 8, Kind: EffectRender}}
	})
	lateRefused := with(acceptedA(), func(s *State) {
		s.Now, s.LastEffect = 3000, 6
		a := &s.Sessions[0]
		a.Seen, a.Activity, a.Told = obs(1, 6), ActivityTurn, Work{Busy: true, Owes: true, Queued: true}
		u := &s.Tasks[0]
		u.Closed, u.Inv, u.Phase = 1, Invocation{}, TaskQueued
	})

	return []sequence{
		{
			name: "a result of launch 1 after the death changes nothing of launch 2's invocation, and a repeated error " +
				"result is stale",
			control: "a result's launch and send are not read against the open invocation, so launch 1's late error " +
				"requeues launch 2's invocation; or a result consumed once is applied again",
			start: runningA(),
			steps: []step{
				{NewDown(4000, Down{Agent: agentA, Launch: 1, Cause: "died", Cut: true}), died, []Effect{
					invalidate(8, agentA, taskA, 1), openDeliver(9, taskA, 2, core.StartBound),
					work(10, agentA, Work{Busy: true, Owes: true, Queued: true})}},
				{NewUp(5000, Up{Agent: agentA, Launch: 2}), up2, []Effect{work(11, agentA, Work{Owes: true, Queued: true, Quiet: true})}},
				{NewFacts(5000, agentA, readyFacts("implementer", 2)), rendering2, []Effect{render(12, agentA, taskA, 2),
					work(13, agentA, Work{Busy: true, Owes: true})}},
				{NewRendered(5100, Rendered{Effect: 12, Digest: "d2"}), prompting2, []Effect{promptA2}},
				{NewPromptResult(5200, overloaded(1, 1, obs(1, 7))), with(prompting2, func(s *State) { s.Now = 5200 }), nil},
				{NewPromptAnswer(5300, PromptAnswer{Effect: 14, Obs: obs(1, 2), Outcome: AnswerAccepted}), accepted2,
					[]Effect{alarm(15, 5300+2*minute)}},
				{NewPromptResult(6000, overloaded(2, 2, obs(1, 3))), retried2, []Effect{
					closeDeliver(16, taskA, 2), openDeliver(17, taskA, 3, core.DeliverBound),
					work(18, agentA, Work{Owes: true, Quiet: true}), alarm(19, 36_000)}},
				{NewPromptResult(6100, overloaded(2, 2, obs(1, 4))), with(retried2, func(s *State) { s.Now = 6100 }), nil},
			},
		},
		{
			name: "a result naming another launch than its invocation's changes nothing, even when its send is inside " +
				"the invocation",
			control: "a result is judged stale by its send numbers alone, so a result naming launch 1 ends the task " +
				"launch 2 runs",
			start: accepted2,
			steps: []step{
				{NewPromptResult(5400, ran(2, obs(1, 4))), with(accepted2, func(s *State) { s.Now = 5400 }), nil},
			},
		},
		{
			name: "a provider-error retry after a start opens a new deliver episode, which the retry's start closes " +
				"with no second task_started",
			control: "requeued opens no episode for a task that started, so the retry waits with no obligation; or a " +
				"start of a task that started once closes nothing, or tells task_started again",
			start: runningA(),
			steps: []step{
				{NewPromptResult(4000, overloaded(1, 1, obs(1, 7))), errored, []Effect{
					openDeliver(8, taskA, 2, core.DeliverBound), alarm(9, 34_000)}},
				{NewTurnEnded(5000, turnOf(obs(1, 8))), erroredIdle, []Effect{progress(10, agentA), work(11, agentA, Work{Owes: true, Quiet: true})}},
				{NewTick(34_000), retryRendering, []Effect{render(12, agentA, taskA, 2), work(13, agentA, Work{Busy: true, Owes: true}),
					alarm(14, 2300+2*minute)}},
				{NewRendered(34_100, Rendered{Effect: 12, Digest: "d2"}), retryPrompting, []Effect{retryPrompt}},
				{NewPromptAnswer(34_200, PromptAnswer{Effect: 15, Obs: obs(1, 9), Outcome: AnswerAccepted}), retryAccepted,
					[]Effect{alarm(16, 34_200+2*minute)}},
				{NewTurnStarted(35_000, turnOf(obs(1, 10))), retryStarted, []Effect{closeDeliver(17, taskA, 2)}},
			},
		},
		{
			name:    "the result of a running task closes the deliver record it still carries before the task goes",
			control: "a result confirms only a task not yet running, so the record outlives its carrier",
			start: with(runningA(), func(s *State) {
				s.LastEpisode = 2
				s.Owed = []Owed{{Kind: KindDeliver, Subject: taskA, Episode: 2, Carrier: taskA}}
			}),
			steps: []step{
				{NewPromptResult(4000, ran(1, obs(1, 7))), with(runningA(), func(s *State) {
					s.Now, s.LastEffect, s.LastEpisode, s.Alarm = 4000, 10, 2, 3000+hour
					s.Sessions[0].Seen, s.Sessions[0].TurnBy = obs(1, 7), ""
					s.Tasks = nil
				}), []Effect{closeDeliver(8, taskA, 2), ended(9, agentA, taskA, 1, true, assignment()), alarm(10, 3000+hour)}},
			},
		},
		{
			name:    "render, prepare and prompt each happen once per invocation, and a resend sends the same digest",
			control: "a send renders and prepares again in an invocation that already rendered and prepared",
			start:   idleA(),
			steps: []step{
				{NewTaskReady(2000, readyStartAt), renderingStartAt, readiedA()},
				{NewRendered(2200, Rendered{Effect: 2, Digest: "d1"}), preparing, []Effect{prepare(4, agentA, 1, taskA, 1)}},
				{NewPrepared(2300, Prepared{Effect: 4, Obs: obs(1, 2), Outcome: PrepareOK}), prepared, []Effect{promptA(5, 1, 1, 1, "d1")}},
				{NewPromptAnswer(2400, PromptAnswer{Effect: 5, Outcome: AnswerLost}), lost, []Effect{askState(6, agentA, 1),
					work(7, agentA, Work{Busy: true, Owes: true, Queued: true})}},
				{NewAgentState(2500, AgentState{Effect: 6, Obs: obs(1, 3)}), sentAgain, []Effect{promptA(8, 1, 1, 2, "d1"),
					work(9, agentA, Work{Busy: true, Owes: true})}},
			},
		},
		{
			name:    "a worker whose session died holding nothing is sent the relaunch record's task, and its start clears the end",
			control: "no relaunch record's task is added, so the next session is never told how the last one ended",
			start:   idleA(),
			steps: []step{
				{NewDown(2000, Down{Agent: agentA, Launch: 1, Cause: "died", Cut: true}), diedIdle, []Effect{work(1, agentA, Work{Busy: true})}},
				{NewUp(3000, Up{Agent: agentA, Launch: 2}), recordOwed, []Effect{openDeliver(2, relaunch, 1, core.DeliverBound),
					work(3, agentA, Work{Owes: true, Queued: true, Quiet: true})}},
				{NewFacts(3000, agentA, readyFacts("implementer", 2)), recordRendering, []Effect{render(4, agentA, relaunch, 1),
					work(5, agentA, Work{Busy: true, Owes: true})}},
				{NewRendered(3100, Rendered{Effect: 4, Digest: "r1"}), recordPrompting, []Effect{recordPrompt}},
				{NewPromptAnswer(3200, PromptAnswer{Effect: 6, Obs: obs(1, 2), Outcome: AnswerAccepted}), recordAccepted,
					[]Effect{alarm(7, 3200+2*minute)}},
				{NewTurnStarted(3300, Turn{Agent: agentA, Launch: 2, Obs: obs(1, 3)}), recordStarted, []Effect{
					closeDeliver(8, relaunch, 1), started(9, agentA, relaunch, 1)}},
			},
		},
		{
			name:    "the prompt failure that reaches the limit asks for the session's replacement",
			control: "a charge at the limit asks for nothing",
			start:   nearLimit,
			steps: []step{
				{NewTick(2300 + 2*minute), replaced, []Effect{replace(6, agentA, 1, "its prompts failed"), promptA(7, 1, 1, 2, "d1"), alarm(8, 0)}},
			},
		},
		{
			name:    "a refused prompt that reaches the retire limit asks for the agent's failure, and the task goes again in a new invocation",
			control: "the retire limit asks for a replacement again rather than the agent's failure",
			start:   lastRetire,
			steps: []step{
				{NewPromptAnswer(2300, PromptAnswer{Effect: 4, Obs: obs(1, 5), Outcome: AnswerRefused}), failed, []Effect{
					fail(5, agentA, 1, "prompt_retires_exhausted"), render(6, agentA, taskA, 2)}},
			},
		},
		{
			name:    "a busy answer gives the turn to the agent, and the task goes again in a new invocation once that turn ends",
			control: "a busy answer leaves the session idle, so the task is sent again into the agent's own turn",
			start:   promptingA(),
			steps: []step{
				{NewPromptAnswer(2300, PromptAnswer{Effect: 4, Obs: obs(1, 6), Outcome: AnswerBusy}), busyAnswered, []Effect{
					work(5, agentA, Work{Busy: true, Owes: true, Queued: true}), alarm(6, hour)}},
				{NewTurnEnded(3000, turnOf(obs(1, 7))), busyTurnEnded, []Effect{progress(7, agentA), render(8, agentA, taskA, 2),
					work(9, agentA, Work{Busy: true, Owes: true}), alarm(10, 0)}},
			},
		},
		{
			name:    "a late busy refusal requeues an accepted task, and a refused turn the provider refuses again asks for the agent's failure",
			control: "a refused turn's outcome asks for nothing",
			start:   acceptedA(),
			steps: []step{
				{NewLateRefusal(3000, LateRefusal{Agent: agentA, Launch: 1, Obs: obs(1, 6), Task: taskA, Send: 1, Code: "session_busy"}),
					lateRefused, []Effect{work(6, agentA, Work{Busy: true, Owes: true, Queued: true})}},
				{NewTurnOutcome(4000, TurnOutcome{Agent: agentA, Launch: 1, Obs: obs(1, 7), Refused: true, HTTPStatus: 400, Code: "invalid_request"}),
					with(lateRefused, func(s *State) {
						s.Now, s.LastEffect = 4000, 7
						s.Sessions[0].Seen = obs(1, 7)
					}), []Effect{fail(7, agentA, 1, "provider_error")}},
			},
		},
	}
}
