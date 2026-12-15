package sessions

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// The obligation subjects of the implementer's waits w1 and w2 and of the controller's wait wc.
const (
	subjectW1 = impl + "/w1"
	subjectW2 = impl + "/w2"
	subjectWc = ctlKey + "/wc"
)

func waiting(launch int64) Facts {
	return implFacts(launch, func(f *Facts) { f.Ready, f.Sendable, f.Waiting = true, true, true })
}

func declare(at core.Time, wait string, until core.Time) Event {
	return NewWaitDeclared(at, WaitDeclared{Wait: wait, Agent: impl, Run: "r1", For: until - at})
}

func endWaitEvent(at core.Time, cause string) Event {
	return NewWaitEnded(at, WaitEnded{Agent: impl, Cause: cause})
}

// declared is the link of the implementer's first wait w1, declared at 41000 until 101000, on
// readyImpl.
func declared() link {
	return link{declare(41000, "w1", 101000), func(s *State) {
		s.Waits = []Wait{{ID: "w1", Agent: impl, Run: "r1", Until: 101000, Episode: 1}}
		s.LastEpisode = 1
		agentIn(s, impl).Told = waiting(1)
	}, []Effect{openEff(10, subjectW1, 1, arch, 101000), factsEff(11, impl, waiting(1))}}
}

func waitSequences() []sequence {
	l := Defaults()
	ctl := controllerAgent()
	ctl.Proc, ctl.Launch, ctl.Effect, ctl.Mode, ctl.Plugin = ProcReady, 1, 1, ModeSpawn, 50
	ctl.Work = Work{Busy: true}
	ctl.Told = ctlFacts(1, func(f *Facts) { f.Ready, f.Sendable = true, true })
	readyController := State{Now: 40000, LastEffect: 9, LastSeq: 1, Agents: []Agent{ctl}}
	ctlWaiting := ctlFacts(1, func(f *Facts) { f.Ready, f.Sendable, f.Waiting = true, true, true })
	paused := implFacts(1, func(f *Facts) { f.Ready, f.Recipient, f.Blocked, f.Waiting = true, false, BlockedPaused, true })
	parked := implFacts(1, func(f *Facts) { f.Ready, f.Recipient, f.Blocked, f.Waiting = true, false, BlockedBacklog, true })
	back := implFacts(1, func(f *Facts) { f.Ready, f.Recipient, f.Waiting = true, false, true })
	readyTester := func(waiting bool) Facts {
		f := testerFacts(1)
		f.Ready, f.Sendable, f.Waiting = true, true, waiting
		return f
	}
	twoReady := with(readyImpl(Work{}), func(s *State) {
		s.Agents = append(s.Agents, Agent{Key: tester, Issue: issueKey, Role: "tester", Backend: "omp", Profile: "p1",
			Wants: stepWant(), Proc: ProcReady, Launch: 1, Pod: podName, Effect: 2, Mode: ModeSpawn, Plugin: 50, Told: readyTester(false)})
	})
	// checkOnly is the ready, busy implementer wanted for a check alone, which needs no admission.
	checkOnly := with(readyImpl(Work{Busy: true}), func(s *State) {
		s.Agents[0].Wants = []Want{{Reason: ReasonCheck, Ref: "c"}}
	})
	notRecipient := implFacts(1, func(f *Facts) { f.Ready, f.Recipient = true, false })
	parkedNotWaiting := implFacts(1, func(f *Facts) { f.Ready, f.Recipient, f.Blocked = true, false, BlockedBacklog })
	pausedWaiting := implFacts(1, func(f *Facts) {
		f.Ready, f.Recipient, f.Blocked, f.Waiting = true, false, BlockedPaused, true
	})
	// closedCheck is checkOnly's facts once its issue is closed: a closed issue's check wants no
	// session, so its busy agent is not sendable.
	closedCheck := implFacts(1, func(f *Facts) { f.Ready, f.Recipient = true, false })
	return []sequence{
		seq("a declared wait opens its obligation owed to the issue's first owner until its time, and wait_ended closes it with its cause",
			"wait_ended removes the wait and closes nothing",
			l, readyImpl(Work{}),
			declared(),
			link{NewWaitEnded(50000, WaitEnded{Agent: impl, Cause: WaitEndedTask, Task: "t9"}), func(s *State) {
				s.Waits = nil
				agentIn(s, impl).Told = readyFacts(1)
			}, []Effect{closeEff(12, subjectW1, 1, core.Task), factsEff(13, impl, readyFacts(1))}},
		),
		seq("a new wait closes the agent's earlier one as new_wait, and an end that names the earlier one changes nothing",
			"a new wait takes the earlier one's place without closing it",
			l, readyImpl(Work{}),
			declared(),
			link{declare(50000, "w2", 80000), func(s *State) {
				s.Waits = []Wait{{ID: "w2", Agent: impl, Run: "r1", Until: 80000, Episode: 2}}
				s.LastEpisode = 2
			}, []Effect{closeEff(12, subjectW1, 1, core.NewWait), openEff(13, subjectW2, 2, arch, 80000)}},
			link{NewWaitEnded(51000, WaitEnded{Agent: impl, Wait: "w1", Cause: WaitEndedRunEnd}), nil, nil},
		),
		seq("a wait for no time changes nothing",
			"wait_declared stores a wait of For <= 0 and opens it until its own declaration",
			l, readyImpl(Work{}),
			link{declare(41000, "w1", 41000), nil, nil},
			link{declare(42000, "w2", 41000), nil, nil},
		),
		seq("a wait id that holds a / is refused, and the agent's open wait stays",
			"wait_declared takes a wait id holding /, so its subject no longer names one agent's one wait",
			l, readyImpl(Work{}),
			declared(),
			link{declare(42000, "w/2", 102000), nil, nil},
		),
		seq("the controller's own wait is owed to the operator",
			"a wait's owner is read from an issue the controller does not have, so its wait is owed to no one",
			l, readyController,
			link{NewWaitDeclared(41000, WaitDeclared{Wait: "wc", Agent: ctlKey, For: 60000}), func(s *State) {
				s.Waits = []Wait{{ID: "wc", Agent: ctlKey, Until: 101000, Episode: 1}}
				s.LastEpisode = 1
				agentIn(s, ctlKey).Told = ctlWaiting
			}, []Effect{openEff(10, subjectWc, 1, "operator", 101000), factsEff(11, ctlKey, ctlWaiting)}},
		),
		seq("two agents' waits of the same id open two subjects, and the work point of one wakes only that one",
			"a wait's subject is its id alone, so two agents' waits of one id open the same subject",
			l, twoReady,
			link{declare(41000, "x", 101000), func(s *State) {
				s.Waits = []Wait{{ID: "x", Agent: impl, Run: "r1", Until: 101000, Episode: 1}}
				s.LastEpisode = 1
				agentIn(s, impl).Told = waiting(1)
			}, []Effect{openEff(10, impl+"/x", 1, arch, 101000), factsEff(11, impl, waiting(1))}},
			link{NewWaitDeclared(42000, WaitDeclared{Wait: "x", Agent: tester, Run: "r2", For: 60000}), func(s *State) {
				s.Waits = append(s.Waits, Wait{ID: "x", Agent: tester, Run: "r2", Until: 102000, Episode: 2})
				s.LastEpisode = 2
				agentIn(s, tester).Told = readyTester(true)
			}, []Effect{openEff(12, tester+"/x", 2, arch, 102000), factsEff(13, tester, readyTester(true))}},
			link{NewWorkPoint(102000, KindWait, tester+"/x", 2), func(s *State) {
				s.Waits = s.Waits[:1]
				agentIn(s, tester).Told = readyTester(false)
			}, []Effect{
				wakeEff(14, "wait:"+tester+"/x:2", tester, "r2", "x"), closeEff(15, tester+"/x", 2, core.Woken),
				factsEff(16, tester, readyTester(false)),
			}},
		),
		seq("the run's end withdraws the wait: its obligation is mooted, not closed",
			"run_end closes the wait's obligation as if its work had come",
			l, readyImpl(Work{}),
			declared(),
			link{endWaitEvent(50000, WaitEndedRunEnd), func(s *State) {
				s.Waits = nil
				agentIn(s, impl).Told = readyFacts(1)
			}, []Effect{mootEff(12, subjectW1, 1, core.RunEnd), factsEff(13, impl, readyFacts(1))}},
		),
		seq("a fresh session carries the wait over, open, and once its time has passed the wanted agent is woken",
			"wait_ended of fresh ends the wait, so the fresh session is never woken",
			l, readyImpl(Work{}),
			declared(),
			link{endWaitEvent(50000, WaitEndedFresh), nil, nil},
			link{endWaitEvent(102000, WaitEndedFresh), func(s *State) {
				s.Waits = nil
				agentIn(s, impl).Told = readyFacts(1)
			}, []Effect{wakeEff(12, "wait:"+subjectW1+":1", impl, "r1", "w1"), closeEff(13, subjectW1, 1, core.Woken), factsEff(14, impl, readyFacts(1))}},
		),
		seq("a pause moots an open wait, and the resume opens it again with its own Until",
			"the resume opens nothing, so a wait mooted by a pause is owed to no one again",
			l, readyImpl(Work{Busy: true}),
			declared(),
			link{NewPauseSet(42000, true), func(s *State) {
				s.Paused = true
				s.Waits[0].Episode = 0
				agentIn(s, impl).Told = paused
			}, []Effect{mootEff(12, subjectW1, 1, core.ProjectPause), factsEff(13, impl, paused)}},
			link{NewPauseSet(120000, false), func(s *State) {
				s.Paused = false
				s.Waits[0].Episode, s.LastEpisode = 2, 2
				agentIn(s, impl).Told = waiting(1)
			}, []Effect{openEff(14, subjectW1, 2, arch, 101000), factsEff(15, impl, waiting(1))}},
			link{NewWorkPoint(120000, KindWait, subjectW1, 2), func(s *State) {
				s.Waits = nil
				agentIn(s, impl).Told = readyFacts(1)
			}, []Effect{wakeEff(16, "wait:"+subjectW1+":2", impl, "r1", "w1"), closeEff(17, subjectW1, 2, core.Woken), factsEff(18, impl, readyFacts(1))}},
		),
		seq("a backlog moots an open wait, and the return to the workflow opens it again",
			"a backlog leaves the wait's obligation open while its issue is parked",
			l, readyImpl(Work{Busy: true}),
			declared(),
			link{issueFacts(50000, Backlog), func(s *State) {
				i := &s.Issues[0]
				i.Status, i.Admission, i.Epoch = Backlog, 0, 2
				i.Op = Op{Kind: OpPark, Phase: PhaseDraining, Epoch: 2, Admission: 5, DrainBy: 1850000}
				s.Waits[0].Episode = 0
				agentIn(s, impl).Told = parked
			}, []Effect{mootEff(12, subjectW1, 1, core.Backlog), factsEff(13, impl, parked), alarmEff(14, 1850000)}},
			link{issueFacts(60000, Workflow), func(s *State) {
				s.Issues[0].Status, s.Issues[0].Epoch = Workflow, 3
				s.Waits[0].Episode, s.LastEpisode = 2, 2
				agentIn(s, impl).Told = back
			}, []Effect{openEff(15, subjectW1, 2, arch, 101000), factsEff(16, impl, back)}},
		),
		seq("a backlog withdraws a wait, and the close of the issue drops it: a closed issue has no run left to owe it",
			"the close opens the withdrawn wait again, so its architect is told of a wait of a closed issue",
			l, readyImpl(Work{Busy: true}),
			declared(),
			link{issueFacts(50000, Backlog), func(s *State) {
				i := &s.Issues[0]
				i.Status, i.Admission, i.Epoch = Backlog, 0, 2
				i.Op = Op{Kind: OpPark, Phase: PhaseDraining, Epoch: 2, Admission: 5, DrainBy: 1850000}
				s.Waits[0].Episode = 0
				agentIn(s, impl).Told = parked
			}, []Effect{mootEff(12, subjectW1, 1, core.Backlog), factsEff(13, impl, parked), alarmEff(14, 1850000)}},
			link{issueFacts(60000, Closed), func(s *State) {
				s.Issues[0].Status = Closed
				s.Waits = nil
				agentIn(s, impl).Told = notRecipient
			}, []Effect{factsEff(15, impl, notRecipient)}},
		),
		seq("a pause then a backlog withdraw a wait once, the return to the workflow while paused opens nothing, and the resume opens it again with the same Until",
			"a wait opens again while the pause that withdrew it still holds",
			l, checkOnly,
			declared(),
			link{NewPauseSet(42000, true), func(s *State) {
				s.Paused = true
				s.Waits[0].Episode = 0
				agentIn(s, impl).Told = paused
			}, []Effect{mootEff(12, subjectW1, 1, core.ProjectPause), factsEff(13, impl, paused)}},
			link{issueFacts(43000, Backlog), func(s *State) {
				i := &s.Issues[0]
				i.Status, i.Admission, i.Epoch = Backlog, 0, 2
				i.Op = Op{Kind: OpPark, Phase: PhaseDraining, Epoch: 2, Admission: 5, DrainBy: 1843000}
				agentIn(s, impl).Told = parked
			}, []Effect{factsEff(14, impl, parked), alarmEff(15, 1843000)}},
			link{issueFacts(44000, Workflow), func(s *State) {
				s.Issues[0].Status, s.Issues[0].Epoch = Workflow, 3
				agentIn(s, impl).Told = paused
			}, []Effect{factsEff(16, impl, paused)}},
			link{NewPauseSet(45000, false), func(s *State) {
				s.Paused = false
				s.Waits[0].Episode, s.LastEpisode = 2, 2
				agentIn(s, impl).Told = back
			}, []Effect{openEff(17, subjectW1, 2, arch, 101000), factsEff(18, impl, back)}},
			link{NewWorkPoint(101000, KindWait, subjectW1, 2), func(s *State) {
				s.Waits = nil
				agentIn(s, impl).Told = notRecipient
			}, []Effect{wakeEff(19, "wait:"+subjectW1+":2", impl, "r1", "w1"), closeEff(20, subjectW1, 2, core.Woken), factsEff(21, impl, notRecipient)}},
		),
		seq("a pause then a backlog withdraw a wait once, the resume while in backlog opens nothing, and the return to the workflow opens it again with the same Until",
			"a wait opens again while the backlog that withdrew it still holds",
			l, checkOnly,
			declared(),
			link{NewPauseSet(42000, true), func(s *State) {
				s.Paused = true
				s.Waits[0].Episode = 0
				agentIn(s, impl).Told = paused
			}, []Effect{mootEff(12, subjectW1, 1, core.ProjectPause), factsEff(13, impl, paused)}},
			link{issueFacts(43000, Backlog), func(s *State) {
				i := &s.Issues[0]
				i.Status, i.Admission, i.Epoch = Backlog, 0, 2
				i.Op = Op{Kind: OpPark, Phase: PhaseDraining, Epoch: 2, Admission: 5, DrainBy: 1843000}
				agentIn(s, impl).Told = parked
			}, []Effect{factsEff(14, impl, parked), alarmEff(15, 1843000)}},
			link{NewPauseSet(44000, false), func(s *State) { s.Paused = false }, nil},
			link{issueFacts(45000, Workflow), func(s *State) {
				s.Issues[0].Status, s.Issues[0].Epoch = Workflow, 3
				s.Waits[0].Episode, s.LastEpisode = 2, 2
				agentIn(s, impl).Told = back
			}, []Effect{openEff(16, subjectW1, 2, arch, 101000), factsEff(17, impl, back)}},
			link{NewWorkPoint(101000, KindWait, subjectW1, 2), func(s *State) {
				s.Waits = nil
				agentIn(s, impl).Told = notRecipient
			}, []Effect{wakeEff(18, "wait:"+subjectW1+":2", impl, "r1", "w1"), closeEff(19, subjectW1, 2, core.Woken), factsEff(20, impl, notRecipient)}},
		),
		seq("a wait declared while its issue is in backlog opens no obligation, and the return to the workflow opens it as its first episode",
			"a wait declared in backlog opens an obligation that stays open, so its work point tells the architect of an issue a person put in backlog",
			l, checkOnly,
			link{issueFacts(41000, Backlog), func(s *State) {
				i := &s.Issues[0]
				i.Status, i.Admission, i.Epoch = Backlog, 0, 2
				i.Op = Op{Kind: OpPark, Phase: PhaseDraining, Epoch: 2, Admission: 5, DrainBy: 1841000}
				agentIn(s, impl).Told = parkedNotWaiting
			}, []Effect{factsEff(10, impl, parkedNotWaiting), alarmEff(11, 1841000)}},
			link{declare(42000, "w1", 102000), func(s *State) {
				s.Waits = []Wait{{ID: "w1", Agent: impl, Run: "r1", Until: 102000}}
				agentIn(s, impl).Told = parked
			}, []Effect{factsEff(12, impl, parked)}},
			link{NewWorkPoint(102000, KindWait, subjectW1, 1), nil, nil},
			link{issueFacts(103000, Workflow), func(s *State) {
				s.Issues[0].Status, s.Issues[0].Epoch = Workflow, 3
				s.Waits[0].Episode, s.LastEpisode = 1, 1
				agentIn(s, impl).Told = back
			}, []Effect{openEff(13, subjectW1, 1, arch, 102000), factsEff(14, impl, back)}},
			link{NewWorkPoint(103500, KindWait, subjectW1, 1), func(s *State) {
				s.Waits = nil
				agentIn(s, impl).Told = notRecipient
			}, []Effect{wakeEff(15, "wait:"+subjectW1+":1", impl, "r1", "w1"), closeEff(16, subjectW1, 1, core.Woken), factsEff(17, impl, notRecipient)}},
		),
		seq("a wait declared while the project is paused opens no obligation, and the resume opens it as its first episode",
			"a wait declared under a pause opens an obligation that stays open, so its work point tells the architect of a project a person paused",
			l, with(checkOnly, func(s *State) { s.Paused = true }),
			link{declare(42000, "w1", 102000), func(s *State) {
				s.Waits = []Wait{{ID: "w1", Agent: impl, Run: "r1", Until: 102000}}
				agentIn(s, impl).Told = pausedWaiting
			}, []Effect{factsEff(10, impl, pausedWaiting)}},
			link{NewPauseSet(43000, false), func(s *State) {
				s.Paused = false
				s.Waits[0].Episode, s.LastEpisode = 1, 1
				agentIn(s, impl).Told = waiting(1)
			}, []Effect{openEff(11, subjectW1, 1, arch, 102000), factsEff(12, impl, waiting(1))}},
		),
		seq("the close of an issue moots its agents' open waits by the run's end",
			"a close leaves an open wait of the issue open, so an obligation outlives the run it belongs to",
			l, checkOnly,
			declared(),
			link{issueFacts(50000, Closed), func(s *State) {
				s.Issues[0].Status = Closed
				s.Waits = nil
				agentIn(s, impl).Told = closedCheck
			}, []Effect{mootEff(12, subjectW1, 1, core.RunEnd), factsEff(13, impl, closedCheck)}},
		),
		seq("a wait_ended of a cause the core does not take from outside is refused, the wait stays open, and its work point wakes it",
			"wait_ended closes the wait with any cause, so an outside woken ends the work with no wake",
			l, readyImpl(Work{}),
			declared(),
			link{NewWaitEnded(50000, WaitEnded{Agent: impl, Wait: "w1", Cause: "woken"}), nil, []Effect{
				{ID: 12, Kind: EffectRefused, Refused: Refusal{Event: EventWaitEnded, Agent: impl, Wait: "w1", Cause: "woken"}},
			}},
			link{NewWorkPoint(101000, KindWait, subjectW1, 1), func(s *State) {
				s.Waits = nil
				agentIn(s, impl).Told = readyFacts(1)
			}, []Effect{wakeEff(13, "wait:"+subjectW1+":1", impl, "r1", "w1"), closeEff(14, subjectW1, 1, core.Woken), factsEff(15, impl, readyFacts(1))}},
		),
	}
}

func TestWaitsTableCatchesPlantedFaults(t *testing.T) {
	t.Parallel()
	requireCaught(t, waitSequences(), []plant{
		dropping(EffectClose),
		dropping(EffectMoot),
		{"opens every obligation twice", func(l Limits, s State, e Event) (State, []Effect) {
			got, effects := Step(l, s, e)
			for _, x := range effects {
				if x.Kind == EffectOpen {
					got.LastEffect++
					x.ID = got.LastEffect
					effects = append(effects, x)
				}
			}
			return got, effects
		}},
	})
}

func workPointSequences() []sequence {
	l := Defaults()
	unwanted := implFacts(1, func(f *Facts) { f.Ready, f.Waiting = true, true })
	dueUnopened := with(readyImpl(Work{}), func(s *State) {
		s.Waits = []Wait{{ID: "w1", Agent: impl, Run: "r1", Until: 101000, Due: true}}
		s.LastEpisode = 1
		s.Agents[0].Told = waiting(1)
	})
	stopped := func(at core.Time, stop bool) Event {
		return NewDesired(at, Desired{Agent: impl, Issue: issueKey, Role: "implementer", Backend: "omp", Profile: "p1",
			Wants: stepWant(), TaskStopped: stop})
	}
	// stoppedWaiting is the idle implementer whose task a person stopped: the stopped task wants no
	// agent, so its session is stopped.
	stoppedWaiting := implFacts(1, func(f *Facts) {
		f.Waiting, f.Recipient, f.Blocked = true, false, BlockedTaskStopped
	})
	// checking is the ready, busy implementer wanted for a check as well as its step, so it is wanted
	// in the workflow before its issue is admitted again.
	checking := with(readyImpl(Work{Busy: true}), func(s *State) {
		s.Agents[0].Wants = []Want{{Reason: ReasonCheck, Ref: "c"}, {Reason: ReasonStep, Ref: "a"}}
	})
	parked := implFacts(1, func(f *Facts) { f.Ready, f.Recipient, f.Blocked, f.Waiting = true, false, BlockedBacklog, true })
	unadmitted := implFacts(1, func(f *Facts) { f.Ready, f.Recipient = true, false })
	unadmittedWaiting := implFacts(1, func(f *Facts) { f.Ready, f.Recipient, f.Waiting = true, false, true })
	return []sequence{
		seq("a wait's work point for a wanted agent wakes it and closes the wait as woken",
			"the work point removes the wait and emits no wake",
			l, readyImpl(Work{}),
			declared(),
			link{NewWorkPoint(101000, KindWait, subjectW1, 1), func(s *State) {
				s.Waits = nil
				agentIn(s, impl).Told = readyFacts(1)
			}, []Effect{wakeEff(12, "wait:"+subjectW1+":1", impl, "r1", "w1"), closeEff(13, subjectW1, 1, core.Woken), factsEff(14, impl, readyFacts(1))}},
		),
		seq("a work point for an agent not wanted marks the wait due and keeps it open, and the agent is woken once wanted again",
			"the work point of a wait whose agent is not wanted ends it, so the agent is never woken",
			l, readyImpl(Work{Busy: true}),
			declared(),
			link{desire(42000, impl, "implementer", nil), func(s *State) {
				a := agentIn(s, impl)
				a.Wants, a.Told = nil, unwanted
			}, []Effect{factsEff(12, impl, unwanted)}},
			link{NewWorkPoint(101000, KindWait, subjectW1, 1), func(s *State) { s.Waits[0].Due = true }, nil},
			link{desire(102000, impl, "implementer", stepWant()), func(s *State) {
				s.Waits = nil
				a := agentIn(s, impl)
				a.Wants, a.Told = stepWant(), readyFacts(1)
			}, []Effect{wakeEff(13, "wait:"+subjectW1+":1", impl, "r1", "w1"), closeEff(14, subjectW1, 1, core.Woken), factsEff(15, impl, readyFacts(1))}},
		),
		seq("a due wait with no open obligation wakes its wanted agent and closes nothing",
			"a due wait is closed although no obligation of it is open",
			l, dueUnopened,
			link{NewTick(102000), func(s *State) {
				s.Waits, s.LastEpisode = nil, 2
				agentIn(s, impl).Told = readyFacts(1)
			}, []Effect{wakeEff(10, "wait:"+subjectW1+":2", impl, "r1", "w1"), factsEff(11, impl, readyFacts(1))}},
		),
		seq("a work point of a wait no longer stored, or of another episode of a stored one, changes nothing",
			"the work point matches the wait by its subject alone, so an old episode's point wakes the new wait",
			l, readyImpl(Work{}),
			declared(),
			link{declare(42000, "w1", 102000), func(s *State) {
				s.Waits = []Wait{{ID: "w1", Agent: impl, Run: "r1", Until: 102000, Episode: 2}}
				s.LastEpisode = 2
			}, []Effect{closeEff(12, subjectW1, 1, core.NewWait), openEff(13, subjectW1, 2, arch, 102000)}},
			link{NewWorkPoint(101000, KindWait, subjectW1, 1), nil, nil},
			link{NewWorkPoint(101500, KindWait, impl+"/w9", 2), nil, nil},
		),
		seq("a work point while the agent's task is stopped marks the wait due and wakes nothing, and the agent is woken once the stop ends",
			"the stopped task's agent stays wanted, so its idle session runs on and the work point wakes it with no task to carry it",
			l, readyImpl(Work{}),
			declared(),
			link{stopped(42000, true), func(s *State) {
				a := agentIn(s, impl)
				a.TaskStopped, a.Told = true, stoppedWaiting
				a.Proc, a.Effect, a.Deadline, a.StopWhy = ProcStopping, 12, 52000, "unwanted"
				s.Pending = []Pending{{ID: 12, Kind: EffectStopSession}}
			}, []Effect{stopEff(12, impl, 1, "unwanted"), downEff(13, impl, 1, "", false), factsEff(14, impl, stoppedWaiting), alarmEff(15, 52000)}},
			link{NewWorkPoint(101000, KindWait, subjectW1, 1), func(s *State) { s.Waits[0].Due = true }, []Effect{alarmEff(16, 0)}},
			link{stopped(102000, false), func(s *State) {
				s.Waits = nil
				a := agentIn(s, impl)
				a.TaskStopped, a.Told, a.OwedSince = false, implFacts(1, nil), 102000
			}, []Effect{wakeEff(17, "wait:"+subjectW1+":1", impl, "r1", "w1"), closeEff(18, subjectW1, 1, core.Woken), factsEff(19, impl, implFacts(1, nil))}},
		),
		seq("each wake of one wait id names its own task: the episode it closes",
			"the wake task names the wait alone, so the delivery core takes the second wake of the id as a repeat",
			l, readyImpl(Work{}),
			declared(),
			link{NewWorkPoint(101000, KindWait, subjectW1, 1), func(s *State) {
				s.Waits = nil
				agentIn(s, impl).Told = readyFacts(1)
			}, []Effect{wakeEff(12, "wait:"+subjectW1+":1", impl, "r1", "w1"), closeEff(13, subjectW1, 1, core.Woken), factsEff(14, impl, readyFacts(1))}},
			link{declare(102000, "w1", 162000), func(s *State) {
				s.Waits = []Wait{{ID: "w1", Agent: impl, Run: "r1", Until: 162000, Episode: 2}}
				s.LastEpisode = 2
				agentIn(s, impl).Told = waiting(1)
			}, []Effect{openEff(15, subjectW1, 2, arch, 162000), factsEff(16, impl, waiting(1))}},
			link{NewWorkPoint(162000, KindWait, subjectW1, 2), func(s *State) {
				s.Waits = nil
				agentIn(s, impl).Told = readyFacts(1)
			}, []Effect{wakeEff(17, "wait:"+subjectW1+":2", impl, "r1", "w1"), closeEff(18, subjectW1, 2, core.Woken), factsEff(19, impl, readyFacts(1))}},
		),
		seq("a backlog after a wait's time, then the return to the workflow, twice: each return opens the wait again and wakes it, each wake naming the episode it closes",
			"the return to the workflow opens no wait a backlog withdrew, so the wait is never woken",
			l, checking,
			link{declare(41000, "w1", 45000), func(s *State) {
				s.Waits = []Wait{{ID: "w1", Agent: impl, Run: "r1", Until: 45000, Episode: 1}}
				s.LastEpisode = 1
				agentIn(s, impl).Told = waiting(1)
			}, []Effect{openEff(10, subjectW1, 1, arch, 45000), factsEff(11, impl, waiting(1))}},
			link{issueFacts(50000, Backlog), func(s *State) {
				i := &s.Issues[0]
				i.Status, i.Admission, i.Epoch = Backlog, 0, 2
				i.Op = Op{Kind: OpPark, Phase: PhaseDraining, Epoch: 2, Admission: 5, DrainBy: 1850000}
				s.Waits[0].Episode, s.Waits[0].Due = 0, true
				agentIn(s, impl).Told = parked
			}, []Effect{mootEff(12, subjectW1, 1, core.Backlog), factsEff(13, impl, parked), alarmEff(14, 1850000)}},
			link{issueFacts(51000, Workflow), func(s *State) {
				s.Issues[0].Status, s.Issues[0].Epoch = Workflow, 3
				s.Waits, s.LastEpisode = nil, 2
				agentIn(s, impl).Told = unadmitted
			}, []Effect{
				openEff(15, subjectW1, 2, arch, 45000), wakeEff(16, "wait:"+subjectW1+":2", impl, "r1", "w1"),
				closeEff(17, subjectW1, 2, core.Woken), factsEff(18, impl, unadmitted),
			}},
			link{declare(52000, "w1", 56000), func(s *State) {
				s.Waits = []Wait{{ID: "w1", Agent: impl, Run: "r1", Until: 56000, Episode: 3}}
				s.LastEpisode = 3
				agentIn(s, impl).Told = unadmittedWaiting
			}, []Effect{openEff(19, subjectW1, 3, arch, 56000), factsEff(20, impl, unadmittedWaiting)}},
			link{issueFacts(60000, Backlog), func(s *State) {
				s.Issues[0].Status, s.Issues[0].Epoch = Backlog, 4
				s.Waits[0].Episode, s.Waits[0].Due = 0, true
				agentIn(s, impl).Told = parked
			}, []Effect{mootEff(21, subjectW1, 3, core.Backlog), factsEff(22, impl, parked)}},
			link{issueFacts(61000, Workflow), func(s *State) {
				s.Issues[0].Status, s.Issues[0].Epoch = Workflow, 5
				s.Waits, s.LastEpisode = nil, 4
				agentIn(s, impl).Told = unadmitted
			}, []Effect{
				openEff(23, subjectW1, 4, arch, 56000), wakeEff(24, "wait:"+subjectW1+":4", impl, "r1", "w1"),
				closeEff(25, subjectW1, 4, core.Woken), factsEff(26, impl, unadmitted),
			}},
		),
	}
}

func TestWorkPointTableCatchesPlantedFaults(t *testing.T) {
	t.Parallel()
	requireCaught(t, workPointSequences(), []plant{
		dropping(EffectWake),
		dropping(EffectClose),
		{"withdraws the wait of an agent not wanted", func(l Limits, s State, e Event) (State, []Effect) {
			got, effects := Step(l, s, e)
			if e.Kind == EventWorkPoint {
				for i := range got.Waits {
					if got.Waits[i].Due {
						got.Waits = append(got.Waits[:i], got.Waits[i+1:]...)
						got.LastEffect++
						effects = append(effects, Effect{ID: got.LastEffect, Kind: EffectMoot,
							Moot: core.Moot{Kind: KindWait, Subject: e.WorkPoint.Subject, Episode: e.WorkPoint.Episode, By: core.NoLongerWanted}})
						break
					}
				}
			}
			return got, effects
		}},
	})
}
