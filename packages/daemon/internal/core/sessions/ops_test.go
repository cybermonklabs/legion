package sessions

import "testing"

// backlogged is the implementer's facts on launch 1 while its issue is in backlog: ready or not,
// frozen or not.
func backlogged(ready, frozen bool) Facts {
	return implFacts(1, func(f *Facts) { f.Ready, f.Recipient, f.Blocked, f.Frozen = ready, false, BlockedBacklog, frozen })
}

func parkSteps() []step {
	return chain(readyImpl(Work{Busy: true, Owes: true}),
		link{issueFacts(50000, Backlog), func(s *State) {
			i := &s.Issues[0]
			i.Status, i.Admission, i.Epoch = Backlog, 0, 2
			i.Op = Op{Kind: OpPark, Phase: PhaseDraining, Epoch: 2, Admission: 5, DrainBy: 1850000}
			agentIn(s, impl).Told = backlogged(true, false)
		}, []Effect{factsEff(10, impl, backlogged(true, false)), alarmEff(11, 1850000)}},
		link{NewWork(60000, impl, Work{Quiet: true}), func(s *State) {
			agentIn(s, impl).Work = Work{Quiet: true}
			op := &s.Issues[0].Op
			op.Phase, op.Target, op.Effect = PhaseFreezing, target1(), 12
			s.Pending = []Pending{{ID: 12, Kind: EffectFreezePod}}
		}, []Effect{podEff(12, EffectFreezePod, 2, false), alarmEff(13, 0)}},
		link{NewBegin(61000, 12), func(s *State) { s.Pending[0].Begun = true }, nil},
		link{NewFrozen(62000, Frozen{Effect: 12, OK: true}), func(s *State) {
			op := &s.Issues[0].Op
			op.Frozen, op.Phase, op.Effect = true, PhaseSaving, 14
			agentIn(s, impl).Told = backlogged(true, true)
			s.Pending = []Pending{{ID: 14, Kind: EffectSaveWork}}
		}, []Effect{podEff(14, EffectSaveWork, 2, false), factsEff(15, impl, backlogged(true, true))}},
		link{NewSaved(64000, Saved{Effect: 14, OK: true, Manifest: manifest1()}), func(s *State) {
			op := &s.Issues[0].Op
			op.Effect, op.Manifest, op.Phase = 0, manifest1(), PhaseStopping
			a := agentIn(s, impl)
			a.Proc, a.Effect, a.Deadline, a.StopWhy, a.Told = ProcStopping, 16, 74000, "backlog", backlogged(false, true)
			s.Pending = []Pending{{ID: 16, Kind: EffectStopSession}}
		}, []Effect{stopEff(16, impl, 1, "backlog"), downEff(17, impl, 1, "", false), factsEff(18, impl, backlogged(false, true)), alarmEff(19, 74000)}},
		link{NewStopped(65000, 16, StopStopped), func(s *State) {
			a := agentIn(s, impl)
			a.Proc, a.Effect, a.Deadline, a.StopWhy = ProcDown, 0, 0, ""
			op := &s.Issues[0].Op
			op.Phase, op.Effect = PhaseReleasing, 20
			s.Pending = []Pending{{ID: 20, Kind: EffectReleasePod}}
		}, []Effect{podEff(20, EffectReleasePod, 2, false), alarmEff(21, 0)}},
		link{NewReleased(66000, Released{Effect: 20, Outcome: ReleaseReleased}), func(s *State) {
			i := &s.Issues[0]
			i.Pod, i.PodUID, i.Volume = "", "", ""
			i.Op.Effect, i.Op.Frozen, i.Op.Phase = 0, false, PhaseReleased
			agentIn(s, impl).Told = backlogged(false, false)
			s.Pending = nil
		}, []Effect{slotEff(22, 5), factsEff(23, impl, backlogged(false, false))}},
		link{issueFacts(67000, Workflow), func(s *State) {
			i := &s.Issues[0]
			i.Pod, i.Status, i.Epoch = podName, Workflow, 3
			agentIn(s, impl).Told = implFacts(1, func(f *Facts) { f.Recipient = false })
		}, []Effect{factsEff(24, impl, implFacts(1, func(f *Facts) { f.Recipient = false }))}},
		link{NewAdmitted(68000, issueKey, 6), func(s *State) {
			i := &s.Issues[0]
			i.Admission, i.Op.Phase, i.Op.Effect = 6, PhaseRestoring, 25
			agentIn(s, impl).OwedSince = 68000
			s.Pending = []Pending{{ID: 25, Kind: EffectRestoreWork}}
		}, []Effect{savedEff(25, EffectRestoreWork, 2)}},
		link{NewRestored(69000, Restored{Effect: 25, OK: true, Pod: podName, PodUID: "uid-2", Volume: "vol-2"}), func(s *State) {
			i := &s.Issues[0]
			i.PodUID, i.Volume, i.Op.Phase, i.Op.Effect = "uid-2", "vol-2", PhaseDropping, 26
			a := agentIn(s, impl)
			a.Proc, a.Launch, a.Effect, a.Deadline, a.Mode = ProcLaunching, 2, 27, 429000, ModeFile
			a.Told = implFacts(2, func(f *Facts) { f.Recipient = false })
			s.Holds = []PodHold{{Pod: podName, Agent: impl, Launch: 2, Phase: HoldStarting}}
			s.Pending = []Pending{{ID: 26, Kind: EffectDropSaved}, {ID: 27, Kind: EffectStartSession}}
			s.LastSeq = 2
		}, []Effect{
			savedEff(26, EffectDropSaved, 2), implStart(27, 2, ModeFile, conv1(), ""),
			factsEff(28, impl, implFacts(2, func(f *Facts) { f.Recipient = false })), alarmEff(29, 429000),
		}},
		link{NewDropped(70000, 26), func(s *State) {
			s.Issues[0].Op = Op{}
			agentIn(s, impl).Told = implFacts(2, nil)
			s.Pending = []Pending{{ID: 27, Kind: EffectStartSession}}
		}, []Effect{factsEff(30, impl, implFacts(2, nil))}},
	)
}

func opSequences() []sequence {
	l := Defaults()
	park := parkSteps()
	replacing := implFacts(1, func(f *Facts) { f.Ready = true })
	return []sequence{
		{
			name:    "a backlog parks the pod: it drains until every agent is quiet, freezes, saves, stops, releases and returns its slot, and a todo with a new admission restores it",
			control: "a good save moves the park to releasing, so its agents are never stopped before the pod goes",
			limits:  l,
			start:   readyImpl(Work{Busy: true, Owes: true}),
			steps:   park,
		},
		seq("a failed save thaws the pod, keeps its processes and its admission, tells the owner once, and freezes again at its retry",
			"the save's owner is told at every failed try (the first-failure test removed)",
			l, park[3].state,
			link{NewSaved(65000, Saved{Effect: 14, Cause: "disk full"}), func(s *State) {
				op := &s.Issues[0].Op
				op.Effect, op.Attempts, op.Cause, op.RetryAt, op.Phase = 17, 1, "disk full", 125000, PhaseThawing
				s.Pending = []Pending{{ID: 17, Kind: EffectThawPod}}
			}, []Effect{tellEff(16, "save:LEG-7:2", arch, issueKey, "save failed: disk full"), podEff(17, EffectThawPod, 2, false)}},
			link{NewThawed(66000, Thawed{Effect: 17}), func(s *State) {
				op := &s.Issues[0].Op
				op.Frozen, op.Effect, op.Phase = false, 0, PhaseDraining
				agentIn(s, impl).Told = backlogged(true, false)
				s.Pending = nil
			}, []Effect{factsEff(18, impl, backlogged(true, false)), alarmEff(19, 125000)}},
			link{NewTick(125000), func(s *State) {
				op := &s.Issues[0].Op
				op.Phase, op.Effect = PhaseFreezing, 20
				s.Pending = []Pending{{ID: 20, Kind: EffectFreezePod}}
			}, []Effect{podEff(20, EffectFreezePod, 2, false), alarmEff(21, 0)}},
			link{NewFrozen(126000, Frozen{Effect: 20, OK: true}), func(s *State) {
				op := &s.Issues[0].Op
				op.Frozen, op.Phase, op.Effect = true, PhaseSaving, 22
				agentIn(s, impl).Told = backlogged(true, true)
				s.Pending = []Pending{{ID: 22, Kind: EffectSaveWork}}
			}, []Effect{podEff(22, EffectSaveWork, 2, false), factsEff(23, impl, backlogged(true, true))}},
			link{NewSaved(127000, Saved{Effect: 22, Cause: "disk full"}), func(s *State) {
				op := &s.Issues[0].Op
				op.Effect, op.Attempts, op.RetryAt, op.Phase = 24, 2, 247000, PhaseThawing
				s.Pending = []Pending{{ID: 24, Kind: EffectThawPod}}
			}, []Effect{podEff(24, EffectThawPod, 2, false)}},
		),
		seq("drift that breaks the pod replaces it on an open step: drain, freeze, save, stop, release, restore and drop, and the agent comes back up",
			"restored keeps the old pod's drift, so a second replacement opens the moment the first ends",
			l, readyImpl(Work{Busy: true, Owes: true}),
			link{NewDrift(50000, Drift{Issue: issueKey, PodUID: "uid-1", Kinds: []string{"enrollment"}}), func(s *State) {
				i := &s.Issues[0]
				i.Drift, i.Epoch = []string{"enrollment"}, 2
				i.Op = Op{Kind: OpReplace, Phase: PhaseDraining, Epoch: 2, DrainBy: 1850000, Cause: "drift"}
				agentIn(s, impl).Told = replacing
			}, []Effect{factsEff(10, impl, replacing), alarmEff(11, 1850000)}},
			link{NewWork(60000, impl, Work{Quiet: true}), func(s *State) {
				agentIn(s, impl).Work = Work{Quiet: true}
				op := &s.Issues[0].Op
				op.Phase, op.Target, op.Effect = PhaseFreezing, target1(), 12
				s.Pending = []Pending{{ID: 12, Kind: EffectFreezePod}}
			}, []Effect{podEff(12, EffectFreezePod, 2, false), alarmEff(13, 0)}},
			link{NewFrozen(61000, Frozen{Effect: 12, OK: true}), func(s *State) {
				op := &s.Issues[0].Op
				op.Frozen, op.Phase, op.Effect = true, PhaseSaving, 14
				agentIn(s, impl).Told = implFacts(1, func(f *Facts) { f.Ready, f.Frozen = true, true })
				s.Pending = []Pending{{ID: 14, Kind: EffectSaveWork}}
			}, []Effect{podEff(14, EffectSaveWork, 2, false), factsEff(15, impl, implFacts(1, func(f *Facts) { f.Ready, f.Frozen = true, true }))}},
			link{NewSaved(62000, Saved{Effect: 14, OK: true, Manifest: manifest1()}), func(s *State) {
				op := &s.Issues[0].Op
				op.Effect, op.Manifest, op.Phase, op.Cause = 0, manifest1(), PhaseStopping, ""
				a := agentIn(s, impl)
				a.Proc, a.Effect, a.Deadline, a.StopWhy, a.OwedSince = ProcStopping, 16, 72000, "pod replacement", 62000
				a.Told = implFacts(1, func(f *Facts) { f.Frozen = true })
				s.Pending = []Pending{{ID: 16, Kind: EffectStopSession}}
			}, []Effect{
				stopEff(16, impl, 1, "pod replacement"), downEff(17, impl, 1, "", false),
				factsEff(18, impl, implFacts(1, func(f *Facts) { f.Frozen = true })), alarmEff(19, 72000),
			}},
			link{NewStopped(63000, 16, StopStopped), func(s *State) {
				a := agentIn(s, impl)
				a.Proc, a.Effect, a.Deadline, a.StopWhy = ProcDown, 0, 0, ""
				op := &s.Issues[0].Op
				op.Phase, op.Effect = PhaseReleasing, 20
				s.Pending = []Pending{{ID: 20, Kind: EffectReleasePod}}
			}, []Effect{podEff(20, EffectReleasePod, 2, false), alarmEff(21, 0)}},
			link{NewReleased(64000, Released{Effect: 20, Outcome: ReleaseReleased}), func(s *State) {
				i := &s.Issues[0]
				i.Pod, i.PodUID, i.Volume = "", "", ""
				i.Op.Frozen, i.Op.Phase, i.Op.Effect = false, PhaseRestoring, 22
				agentIn(s, impl).Told = implFacts(1, nil)
				s.Pending = []Pending{{ID: 22, Kind: EffectRestoreWork}}
			}, []Effect{savedEff(22, EffectRestoreWork, 2), factsEff(23, impl, implFacts(1, nil))}},
			link{NewRestored(65000, Restored{Effect: 22, OK: true, Pod: podName, PodUID: "uid-2", Volume: "vol-2"}), func(s *State) {
				i := &s.Issues[0]
				i.Pod, i.PodUID, i.Volume, i.Drift = podName, "uid-2", "vol-2", nil
				i.Op.Phase, i.Op.Effect = PhaseDropping, 24
				a := agentIn(s, impl)
				a.Proc, a.Launch, a.Effect, a.Deadline, a.Mode, a.Told = ProcLaunching, 2, 25, 425000, ModeFile, implFacts(2, nil)
				s.Holds = []PodHold{{Pod: podName, Agent: impl, Launch: 2, Phase: HoldStarting}}
				s.Pending = []Pending{{ID: 24, Kind: EffectDropSaved}, {ID: 25, Kind: EffectStartSession}}
				s.LastSeq = 2
			}, []Effect{savedEff(24, EffectDropSaved, 2), implStart(25, 2, ModeFile, conv1(), ""), factsEff(26, impl, implFacts(2, nil)), alarmEff(27, 425000)}},
			link{NewDropped(66000, 24), func(s *State) {
				s.Issues[0].Op = Op{}
				s.Pending = []Pending{{ID: 25, Kind: EffectStartSession}}
			}, nil},
			link{NewSpawned(67000, Spawned{Effect: 25, Pod: podName, PodUID: "uid-2"}), func(s *State) {
				agentIn(s, impl).Proc = ProcBooting
				s.Holds[0].Phase, s.Holds[0].Until = HoldLoading, 187000
				s.Pending = nil
			}, []Effect{alarmEff(28, 187000)}},
			link{NewRegistered(68000, Registered{Agent: impl, Launch: 2, Session: "s1", File: "f1", Profile: "p1", Plugin: 50, Born: 1500}), func(s *State) {
				a := agentIn(s, impl)
				a.Proc, a.Deadline = ProcRegistered, 428000
				s.Holds[0].Phase, s.Holds[0].Until = HoldSettling, 98000
			}, []Effect{alarmEff(29, 98000)}},
			link{NewReady(69000, impl, 2), func(s *State) {
				a := agentIn(s, impl)
				a.Proc, a.Deadline, a.OwedSince, a.Told = ProcReady, 0, 0, readyFacts(2)
			}, []Effect{upEff(30, impl, 2, ""), readyEff(31, impl, 2), factsEff(32, impl, readyFacts(2))}},
		),
		seq("a person's replace_pod opens a replacement of the pod",
			"the opening reads the drift alone, so a replace_pod opens nothing",
			l, readyImpl(Work{Busy: true}),
			link{NewReplacePod(50000, issueKey, "a person asked"), func(s *State) {
				i := &s.Issues[0]
				i.Epoch = 2
				i.Op = Op{Kind: OpReplace, Phase: PhaseDraining, Epoch: 2, DrainBy: 1850000, Cause: "a person asked"}
				agentIn(s, impl).Told = replacing
			}, []Effect{factsEff(10, impl, replacing), alarmEff(11, 1850000)}},
		),
		seq("a new admission before the park's freeze began cancels the freeze in the step and ends the park",
			"a cancel of an effect not yet begun leaves it pending, so the park waits for a freeze that never comes",
			l, park[1].state,
			link{issueFacts(61000, Workflow), func(s *State) {
				s.Issues[0].Status, s.Issues[0].Epoch = Workflow, 3
				agentIn(s, impl).Told = replacingNot()
			}, []Effect{factsEff(14, impl, replacingNot())}},
			link{NewAdmitted(62000, issueKey, 6), func(s *State) {
				s.Issues[0].Admission, s.Issues[0].Op = 6, Op{}
				agentIn(s, impl).Told = readyFacts(1)
				s.Pending = nil
			}, []Effect{slotEff(15, 5), factsEff(16, impl, readyFacts(1))}},
			link{NewFrozen(63000, Frozen{Effect: 12, OK: true}), nil, nil},
		),
		seq("a new admission after the park's freeze began waits for the freeze, thaws the pod and then ends the park",
			"a cancel of a begun effect ends the op at once, so a freeze still under way is never thawed",
			l, park[2].state,
			link{issueFacts(61500, Workflow), func(s *State) {
				s.Issues[0].Status, s.Issues[0].Epoch = Workflow, 3
				agentIn(s, impl).Told = replacingNot()
			}, []Effect{factsEff(14, impl, replacingNot())}},
			link{NewAdmitted(62000, issueKey, 6), func(s *State) {
				s.Issues[0].Admission, s.Issues[0].Op.Back = 6, true
				s.Pending[0].Cancel = true
			}, nil},
			link{NewFrozen(63000, Frozen{Effect: 12, OK: true}), func(s *State) {
				op := &s.Issues[0].Op
				op.Effect, op.Frozen, op.Phase = 15, true, PhaseThawing
				agentIn(s, impl).Told = implFacts(1, func(f *Facts) { f.Ready, f.Recipient, f.Frozen = true, false, true })
				s.Pending = []Pending{{ID: 15, Kind: EffectThawPod}}
			}, []Effect{podEff(15, EffectThawPod, 2, false), factsEff(16, impl, implFacts(1, func(f *Facts) { f.Ready, f.Recipient, f.Frozen = true, false, true }))}},
			link{NewThawed(64000, Thawed{Effect: 15}), func(s *State) {
				s.Issues[0].Op = Op{}
				agentIn(s, impl).Told = readyFacts(1)
				s.Pending = nil
			}, []Effect{slotEff(17, 5), factsEff(18, impl, readyFacts(1))}},
		),
	}
}

// replacingNot is the ready implementer's facts while its issue, back in the workflow, waits for
// the park to end: ready, neither sendable nor a recipient.
func replacingNot() Facts {
	return implFacts(1, func(f *Facts) { f.Ready, f.Recipient = true, false })
}

func TestOpsTableCatchesPlantedFaults(t *testing.T) {
	t.Parallel()
	requireCaught(t, opSequences(), []plant{
		dropping(EffectReturnSlot),
		dropping(EffectThawPod),
		dropping(EffectStopSession),
		dropping(EffectTell),
		{"drops every begin", func(l Limits, s State, e Event) (State, []Effect) {
			if e.Kind == EventBegin {
				e.Kind = EventTick
			}
			return Step(l, s, e)
		}},
	})
}
