package sessions

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

func lineSequences() []sequence {
	l := Defaults()
	rated := Defaults()
	rated.RatePerMinute = 1
	failed := func() State {
		a := implAgent()
		a.Proc, a.Launch, a.Recover, a.OwedSince, a.Mode = ProcFailed, 3, true, 1000, ModeSpawn
		a.Failures, a.Failure = []core.Time{2000, 5000, 10000}, "launch_refused"
		a.Told = implFacts(3, func(f *Facts) { f.Recipient = false })
		return State{Now: 10000, LastEffect: 14, LastSeq: 3, Issues: []Issue{workflowIssue()}, Agents: []Agent{a}}
	}()
	notRecipient := func(blocked string) Facts {
		return implFacts(3, func(f *Facts) { f.Recipient, f.Blocked = false, blocked })
	}
	waitingTester := func(owedSince core.Time) Agent {
		return Agent{Key: tester, Issue: issueKey, Role: "tester", Backend: "omp", Profile: "p1", Wants: stepWant(),
			Proc: ProcWaiting, Line: 2, OwedSince: owedSince, Told: testerFacts(0)}
	}
	return []sequence{
		seq("an unwanted ready agent stops only once its work says it is not busy",
			"R1 stops a ready agent the moment it is unwanted, its turn still running",
			l, readyImpl(Work{Busy: true, Owes: true}),
			link{desire(41000, impl, "implementer", nil), func(s *State) {
				a := agentIn(s, impl)
				a.Wants, a.Told = nil, implFacts(1, func(f *Facts) { f.Ready = true })
			}, []Effect{factsEff(10, impl, implFacts(1, func(f *Facts) { f.Ready = true }))}},
			link{NewWork(42000, impl, Work{Quiet: true}), func(s *State) {
				a := agentIn(s, impl)
				a.Work = Work{Quiet: true}
				a.Proc, a.Effect, a.Deadline, a.StopWhy, a.Told = ProcStopping, 11, 52000, "unwanted", implFacts(1, nil)
				s.Pending = []Pending{{ID: 11, Kind: EffectStopSession}}
			}, []Effect{stopEff(11, impl, 1, "unwanted"), downEff(12, impl, 1, "", false), factsEff(13, impl, implFacts(1, nil)), alarmEff(14, 52000)}},
		),
		seq("a pause and a resume before the turn ends leave the agent running and sendable",
			"R1 stops a busy unwanted agent at once, so a pause ends the turn it began",
			l, readyImpl(Work{Busy: true, Owes: true}),
			link{NewPauseSet(41000, true), func(s *State) {
				s.Paused = true
				agentIn(s, impl).Told = implFacts(1, func(f *Facts) { f.Ready, f.Recipient, f.Blocked = true, false, BlockedPaused })
			}, []Effect{factsEff(10, impl, implFacts(1, func(f *Facts) { f.Ready, f.Recipient, f.Blocked = true, false, BlockedPaused }))}},
			link{NewPauseSet(42000, false), func(s *State) {
				s.Paused = false
				agentIn(s, impl).Told = readyFacts(1)
			}, []Effect{factsEff(11, impl, readyFacts(1))}},
			link{NewWork(43000, impl, Work{Quiet: true}), func(s *State) { agentIn(s, impl).Work = Work{Quiet: true} }, nil},
		),
		seq("a failed agent stays failed through a pause, a resume, a backlog and its return, and only a retry clears it",
			"R5 clears a failure whenever no want is eligible, so a pause or a backlog retries a failed agent",
			l, failed,
			link{NewPauseSet(20000, true), func(s *State) {
				s.Paused = true
				a := agentIn(s, impl)
				a.OwedSince, a.Told = 0, notRecipient(BlockedPaused)
			}, []Effect{factsEff(15, impl, notRecipient(BlockedPaused))}},
			link{NewPauseSet(21000, false), func(s *State) {
				s.Paused = false
				a := agentIn(s, impl)
				a.OwedSince, a.Told = 21000, notRecipient("")
			}, []Effect{factsEff(16, impl, notRecipient(""))}},
			link{issueFacts(22000, Backlog), func(s *State) {
				i := &s.Issues[0]
				i.Status, i.Admission, i.Epoch = Backlog, 0, 2
				i.Op = Op{Kind: OpPark, Phase: PhaseSaving, Epoch: 2, Target: target1(), Admission: 5, Effect: 17, DrainBy: 1822000}
				a := agentIn(s, impl)
				a.OwedSince, a.Told = 0, notRecipient(BlockedBacklog)
				s.Pending = []Pending{{ID: 17, Kind: EffectSaveWork}}
			}, []Effect{podEff(17, EffectSaveWork, 2, false), factsEff(18, impl, notRecipient(BlockedBacklog))}},
			link{issueFacts(23000, Workflow), func(s *State) {
				s.Issues[0].Status, s.Issues[0].Epoch = Workflow, 3
				agentIn(s, impl).Told = notRecipient("")
			}, []Effect{factsEff(19, impl, notRecipient(""))}},
			link{NewRetry(24000, Retry{Agent: impl, By: arch}), func(s *State) {
				a := agentIn(s, impl)
				a.Proc, a.Failure, a.Failures = ProcDown, "", nil
			}, nil},
		),
		seq("a starting hold has no time bound, the loading bound runs from the spawn, and the pod's second agent waits for both",
			"the grant bounds the starting hold by PodLoadBound, so a slow spawn lets the second agent start beside it",
			l, launched(Conversation{}, ModeSpawn),
			link{desire(1500, tester, "tester", stepWant()), func(s *State) {
				s.Agents = append(s.Agents, waitingTester(1500))
				s.LastSeq = 2
			}, []Effect{factsEff(4, tester, testerFacts(0))}},
			link{NewTick(200000), nil, nil},
			link{NewSpawned(200500, Spawned{Effect: 1, Pod: podName, PodUID: "uid-1"}), func(s *State) {
				a := agentIn(s, impl)
				a.Proc, a.Pod = ProcBooting, podName
				s.Holds[0].Phase, s.Holds[0].Until = HoldLoading, 320500
				s.Pending = nil
			}, []Effect{alarmEff(5, 320500)}},
			link{NewTick(320500), func(s *State) {
				a := agentIn(s, tester)
				a.Proc, a.Launch, a.Line, a.Effect, a.Deadline, a.Mode, a.Told = ProcLaunching, 1, 0, 6, 680500, ModeSpawn, testerFacts(1)
				s.Holds = []PodHold{{Pod: podName, Agent: tester, Launch: 1, Phase: HoldStarting}}
				s.Pending = []Pending{{ID: 6, Kind: EffectStartSession}}
			}, []Effect{
				startEff(6, StartSession{Agent: tester, Launch: 1, Issue: issueKey, Role: "tester", Pod: podName, Mode: ModeSpawn}),
				factsEff(7, tester, testerFacts(1)), alarmEff(8, 361000),
			}},
		),
		seq("the start bucket lets one start through and holds the next until its token",
			"the bucket lets every waiting agent through (its held-back test removed)",
			rated, State{Issues: []Issue{podlessIssue()}},
			link{desire(1000, impl, "implementer", stepWant()), func(s *State) {
				a := implAgent()
				a.Proc, a.Launch, a.Effect, a.Deadline, a.Mode, a.OwedSince, a.Told = ProcLaunching, 1, 1, 361000, ModeSpawn, 1000, implFacts(1, nil)
				s.Agents = []Agent{a}
				s.RateTAT, s.LastSeq = 61000, 1
				s.Pending = []Pending{{ID: 1, Kind: EffectStartSession}}
			}, []Effect{
				startEff(1, StartSession{Agent: impl, Launch: 1, Issue: issueKey, Role: "implementer", Mode: ModeSpawn}),
				factsEff(2, impl, implFacts(1, nil)), alarmEff(3, 361000),
			}},
			link{desire(2000, tester, "tester", stepWant()), func(s *State) {
				s.Agents = append(s.Agents, waitingTester(2000))
				s.LastSeq = 2
			}, []Effect{factsEff(4, tester, testerFacts(0)), alarmEff(5, 61000)}},
			link{NewTick(61000), func(s *State) {
				a := agentIn(s, tester)
				a.Proc, a.Launch, a.Line, a.Effect, a.Deadline, a.Mode, a.Told = ProcLaunching, 1, 0, 6, 421000, ModeSpawn, testerFacts(1)
				s.RateTAT = 121000
				s.Pending = append(s.Pending, Pending{ID: 6, Kind: EffectStartSession})
			}, []Effect{
				startEff(6, StartSession{Agent: tester, Launch: 1, Issue: issueKey, Role: "tester", Mode: ModeSpawn}),
				factsEff(7, tester, testerFacts(1)), alarmEff(8, 361000),
			}},
		),
		seq("an agent owed work for RateExemptAfter starts past the bucket, which it does not spend",
			"exempt reads no OwedSince, so an agent owed work past RateExemptAfter still waits for the bucket",
			rated, State{Now: 1000, RateTAT: 5000000, Issues: []Issue{podlessIssue()}},
			link{desire(2000, impl, "implementer", stepWant()), func(s *State) {
				a := implAgent()
				a.Proc, a.Line, a.OwedSince, a.Told = ProcWaiting, 1, 2000, implFacts(0, nil)
				s.Agents = []Agent{a}
				s.LastSeq = 1
			}, []Effect{factsEff(1, impl, implFacts(0, nil)), alarmEff(2, 602000)}},
			link{NewTick(602000), func(s *State) {
				a := agentIn(s, impl)
				a.Proc, a.Launch, a.Line, a.Effect, a.Deadline, a.Mode, a.Told = ProcLaunching, 1, 0, 3, 962000, ModeSpawn, implFacts(1, nil)
				s.Pending = []Pending{{ID: 3, Kind: EffectStartSession}}
			}, []Effect{
				startEff(3, StartSession{Agent: impl, Launch: 1, Issue: issueKey, Role: "implementer", Mode: ModeSpawn}),
				factsEff(4, impl, implFacts(1, nil)), alarmEff(5, 962000),
			}},
		),
		seq("an exempt agent held only by another agent's pod hold sets no alarm at the start bucket's next token",
			"the alarm takes the bucket's next token for any waiting agent, so an exempt one wakes the step at a token it does not wait for",
			rated, func() State {
				a := implAgent()
				a.Proc, a.Launch, a.Effect, a.Deadline, a.Mode, a.OwedSince, a.Told = ProcLaunching, 1, 1, 970000, ModeSpawn, 600000, implFacts(1, nil)
				return State{Now: 610000, Alarm: 970000, LastEffect: 3, LastSeq: 2, RateTAT: 670000, Issues: []Issue{workflowIssue()},
					Agents:  []Agent{a, waitingTester(2000)},
					Holds:   []PodHold{{Pod: podName, Agent: impl, Launch: 1, Phase: HoldStarting}},
					Pending: []Pending{{ID: 1, Kind: EffectStartSession}}}
			}(),
			link{NewSpawned(611000, Spawned{Effect: 1, Pod: podName, PodUID: "uid-1"}), func(s *State) {
				a := agentIn(s, impl)
				a.Proc, a.Pod = ProcBooting, podName
				s.Holds[0].Phase, s.Holds[0].Until = HoldLoading, 731000
				s.Pending = nil
			}, []Effect{alarmEff(4, 731000)}},
			link{NewTick(731000), func(s *State) {
				a := agentIn(s, tester)
				a.Proc, a.Launch, a.Line, a.Effect, a.Deadline, a.Mode, a.Told = ProcLaunching, 1, 0, 5, 1091000, ModeSpawn, testerFacts(1)
				s.Holds = []PodHold{{Pod: podName, Agent: tester, Launch: 1, Phase: HoldStarting}}
				s.Pending = []Pending{{ID: 5, Kind: EffectStartSession}}
			}, []Effect{
				startEff(5, StartSession{Agent: tester, Launch: 1, Issue: issueKey, Role: "tester", Pod: podName, Mode: ModeSpawn}),
				factsEff(6, tester, testerFacts(1)), alarmEff(7, 970000),
			}},
		),
		seq("a desired agent whose issue has no record reads the zero issue: it is not started, blocked by nothing and no recipient",
			"issueOf reads the record its issue's key sorts beside, so an agent whose issue has no record takes a neighbour's facts and starts",
			l, State{Issues: []Issue{{Key: "LEG-9", Status: Workflow, Admission: 3, Rank: 2, Owners: []string{"LEG-9/architect"},
				Pod: "pod-9", PodUID: "uid-9", Volume: "vol-9", Epoch: 1}}},
			link{desire(1000, impl, "implementer", stepWant()), func(s *State) {
				a := implAgent()
				a.Told = Facts{Owner: ownerOperator, Role: "implementer"}
				s.Agents = []Agent{a}
			}, []Effect{factsEff(1, impl, Facts{Owner: ownerOperator, Role: "implementer"})}},
		),
		seq("a controller want of an agent that has an issue makes it not wanted: a worker of a backlog issue is not started and reads blocked by the backlog",
			"a controller want is eligible for every agent, so a worker of an issue in backlog starts",
			l, State{Now: 1000, Issues: []Issue{{Key: issueKey, Status: Backlog, Rank: 1, Owners: []string{arch}, Epoch: 1}}},
			link{desire(2000, impl, "implementer", []Want{{Reason: ReasonController, Ref: "c"}}), func(s *State) {
				a := implAgent()
				a.Wants = []Want{{Reason: ReasonController, Ref: "c"}}
				a.Told = implFacts(0, func(f *Facts) { f.Recipient, f.Blocked = false, BlockedBacklog })
				s.Agents = []Agent{a}
			}, []Effect{factsEff(1, impl, implFacts(0, func(f *Facts) { f.Recipient, f.Blocked = false, BlockedBacklog }))}},
		),
	}
}

func TestLineTableCatchesPlantedFaults(t *testing.T) {
	t.Parallel()
	requireCaught(t, lineSequences(), []plant{
		dropping(EffectStartSession),
		dropping(EffectFacts),
		{"ignores the pause", func(l Limits, s State, e Event) (State, []Effect) {
			if e.Kind == EventPauseSet {
				e.Kind = EventTick
			}
			return Step(l, s, e)
		}},
	})
}
