package sessions

import (
	"slices"
	"testing"
)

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

// replaceSteps is LEG-7's pod replaced on a breaking drift while its implementer is busy, until the
// implementer is ready again in the new pod.
func replaceSteps() []step {
	replacing := implFacts(1, func(f *Facts) { f.Ready = true })
	return chain(readyImpl(Work{Busy: true, Owes: true}),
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
			i.Pod, i.PodUID, i.Volume, i.Drift = "", "", "", nil
			i.Op.Frozen, i.Op.Phase, i.Op.Effect = false, PhaseRestoring, 22
			agentIn(s, impl).Told = implFacts(1, nil)
			s.Pending = []Pending{{ID: 22, Kind: EffectRestoreWork}}
		}, []Effect{savedEff(22, EffectRestoreWork, 2), factsEff(23, impl, implFacts(1, nil))}},
		link{NewRestored(65000, Restored{Effect: 22, OK: true, Pod: podName, PodUID: "uid-2", Volume: "vol-2"}), func(s *State) {
			i := &s.Issues[0]
			i.Pod, i.PodUID, i.Volume = podName, "uid-2", "vol-2"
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
	)
}

func opSequences() []sequence {
	l := Defaults()
	park := parkSteps()
	replace := replaceSteps()
	replacing := implFacts(1, func(f *Facts) { f.Ready = true })
	back := chain(park[2].state,
		link{issueFacts(61500, Workflow), func(s *State) {
			s.Issues[0].Status, s.Issues[0].Epoch = Workflow, 3
			agentIn(s, impl).Told = replacingNot()
		}, []Effect{factsEff(14, impl, replacingNot())}},
		link{NewAdmitted(62000, issueKey, 6), func(s *State) {
			s.Issues[0].Admission, s.Issues[0].Op.Back = 6, true
			s.Pending[0].Cancel = true
		}, nil},
	)
	// closedIssue is LEG-7 closed with its implementer ready and busy on a check, which a closed issue
	// does not want.
	closedIssue := with(readyImpl(Work{Busy: true, Owes: true}), func(s *State) {
		s.Issues[0].Status = Closed
		a := &s.Agents[0]
		a.Wants = []Want{{Reason: ReasonCheck, Ref: "c"}}
		a.Told = implFacts(1, func(f *Facts) { f.Ready, f.Recipient = true, false })
	})
	// podSeenIssue is LEG-7 known only through pod_seen, with its implementer ready and busy on a retro,
	// which an issue with no facts does not want.
	podSeenIssue := with(readyImpl(Work{Busy: true, Owes: true}), func(s *State) {
		s.Issues[0] = Issue{Key: issueKey, Pod: podName, PodUID: "uid-1", Volume: "vol-1"}
		a := &s.Agents[0]
		a.Wants = []Want{{Reason: ReasonRetro, Ref: "r"}}
		a.Told = Facts{Launch: 1, Ready: true, Owner: ownerOperator, Role: "implementer"}
	})
	failedSave := chain(park[3].state,
		link{NewSaved(65000, Saved{Effect: 14, Cause: "disk full"}), func(s *State) {
			op := &s.Issues[0].Op
			op.Effect, op.Attempts, op.Cause, op.RetryAt, op.Phase, op.SaveTold = 17, 1, "disk full", 125000, PhaseThawing, true
			s.Pending = []Pending{{ID: 17, Kind: EffectThawPod}}
		}, []Effect{tellEff(16, "save:LEG-7:2", arch, issueKey, "save failed: disk full"), podEff(17, EffectThawPod, 2, false)}},
	)
	// kept is a park whose pod was evicted while it froze: its volume is kept, a first save of it
	// found no pod again, and it drains toward the next retry.
	kept := chain(park[2].state,
		link{NewPodEnded(61500, PodEnded{Pod: podName, Ended: []Ended{{Agent: impl, Launch: 1, Cause: "pod evicted"}}}), func(s *State) {
			a := agentIn(s, impl)
			a.Proc, a.Effect, a.Recover, a.Told = ProcDown, 0, true, backlogged(false, false)
		}, []Effect{downEff(14, impl, 1, "pod evicted", false), factsEff(15, impl, backlogged(false, false))}},
		link{NewFrozen(62000, Frozen{Effect: 12, Moved: true, Live: Target{Volume: "vol-1"}}), func(s *State) {
			i := &s.Issues[0]
			i.Pod, i.PodUID = "", ""
			i.Op.Phase, i.Op.Effect, i.Op.Attempts, i.Op.RetryAt, i.Op.SaveTold = PhaseDraining, 0, 1, 122000, true
			s.Pending = nil
		}, []Effect{tellEff(16, "save:LEG-7:2", arch, issueKey, "save failed: no live pod holds its volume"), alarmEff(17, 122000)}},
		link{NewTick(122000), func(s *State) {
			op := &s.Issues[0].Op
			op.Target, op.Phase, op.Effect = Target{Volume: "vol-1"}, PhaseSaving, 18
			s.Pending = []Pending{{ID: 18, Kind: EffectSaveWork}}
		}, []Effect{targetEff(18, EffectSaveWork, 2, Target{Volume: "vol-1"}), alarmEff(19, 0)}},
		link{NewSaved(123000, Saved{Effect: 18, Moved: true, Live: Target{Volume: "vol-1"}}), func(s *State) {
			op := &s.Issues[0].Op
			op.Phase, op.Effect, op.Attempts, op.RetryAt = PhaseDraining, 0, 2, 243000
			s.Pending = nil
		}, []Effect{alarmEff(20, 243000)}},
	)
	return []sequence{
		{
			name:    "a backlog parks the pod: it drains until every agent is quiet, freezes, saves, stops, releases and returns its slot, and a todo with a new admission restores it",
			control: "a good save moves the park to releasing, so its agents are never stopped before the pod goes",
			limits:  l,
			start:   readyImpl(Work{Busy: true, Owes: true}),
			steps:   park,
		},
		{
			name:    "a failed save thaws the pod, keeps its processes and its admission, tells the owner once, and freezes again at its retry",
			control: "the save's owner is told at every failed try (the first-failure test removed)",
			limits:  l,
			start:   park[3].state,
			steps: slices.Concat(failedSave, chain(failedSave[0].state,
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
			)),
		},
		{
			name:    "drift that breaks the pod replaces it on an open step: drain, freeze, save, stop, release, restore and drop, and the agent comes back up",
			control: "released keeps the old pod's drift, so a second replacement opens the moment the first ends",
			limits:  l,
			start:   readyImpl(Work{Busy: true, Owes: true}),
			steps:   replace,
		},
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
		{
			name:    "a new admission after the park's freeze began waits for the freeze, thaws the pod and then ends the park",
			control: "a cancel of a begun effect ends the op at once, so a freeze still under way is never thawed",
			limits:  l,
			start:   park[2].state,
			steps: slices.Concat(back, chain(back[1].state,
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
			)),
		},
		seq("an admission that comes after its issue moved to backlog is given back in its step, and the park keeps its own allocation and goes on draining",
			"admitted applies to an issue outside the workflow: it ends the backlog issue's park early, so the issue keeps allocation 8 and its pod",
			l, desiredBeforeIssue(),
			link{issueFacts(2000, Workflow), func(s *State) {
				s.Issues = []Issue{{Key: issueKey, Status: Workflow, Rank: 1, Owners: []string{arch}, Pod: podName}}
				agentIn(s, impl).Told = implFacts(0, func(f *Facts) { f.Recipient = false })
			}, []Effect{factsEff(2, impl, implFacts(0, func(f *Facts) { f.Recipient = false }))}},
			link{NewAdmitted(3000, issueKey, 7), func(s *State) {
				s.Issues[0].Admission = 7
				a := agentIn(s, impl)
				a.Proc, a.Launch, a.Effect, a.Deadline, a.Mode, a.OwedSince, a.Told = ProcLaunching, 1, 3, 363000, ModeSpawn, 3000, implFacts(1, nil)
				s.Holds = []PodHold{{Pod: podName, Agent: impl, Launch: 1, Phase: HoldStarting}}
				s.Pending = []Pending{{ID: 3, Kind: EffectStartSession}}
				s.LastSeq = 1
			}, []Effect{implStart(3, 1, ModeSpawn, Conversation{}, ""), factsEff(4, impl, implFacts(1, nil)), alarmEff(5, 363000)}},
			link{issueFacts(4000, Backlog), func(s *State) {
				i := &s.Issues[0]
				i.Status, i.Admission, i.Epoch = Backlog, 0, 1
				i.Op = Op{Kind: OpPark, Phase: PhaseDraining, Epoch: 1, Admission: 7, DrainBy: 1804000}
				a := agentIn(s, impl)
				a.OwedSince, a.Told = 0, implFacts(1, func(f *Facts) { f.Recipient, f.Blocked = false, BlockedBacklog })
			}, []Effect{factsEff(6, impl, implFacts(1, func(f *Facts) { f.Recipient, f.Blocked = false, BlockedBacklog }))}},
			link{NewAdmitted(5000, issueKey, 8), nil, []Effect{slotEff(7, 8)}},
		),
		seq("an admission for an issue the core has no record of is given back and makes no record",
			"admitted of an issue with no record is dropped, so its allocation is never given back",
			l, State{Now: 1000},
			link{NewAdmitted(2000, issueKey, 4), nil, []Effect{slotEff(1, 4)}},
		),
		seq("a freeze that finds the pod moved records the live pod, and the park drains again and freezes that pod",
			"frozen reads no Moved: a moved freeze is a failed one, tried again on the pod that is gone",
			l, park[2].state,
			link{NewFrozen(62000, Frozen{Effect: 12, Moved: true, Live: target2()}), func(s *State) {
				i := &s.Issues[0]
				i.PodUID, i.Volume = "uid-2", "vol-2"
				i.Op.Target, i.Op.Effect = target2(), 14
				s.Pending = []Pending{{ID: 14, Kind: EffectFreezePod}}
			}, []Effect{targetEff(14, EffectFreezePod, 2, target2())}},
		),
		seq("a save that finds neither pod nor volume tells the owner its work is lost, releases what is left, and that release ends the park",
			"a save that finds neither pod nor volume releases with no word to the owner that the unsaved work is lost",
			l, park[3].state,
			link{NewPodEnded(63000, PodEnded{Pod: podName, Ended: []Ended{{Agent: impl, Launch: 1, Cause: "pod evicted"}}}), func(s *State) {
				a := agentIn(s, impl)
				a.Proc, a.Effect, a.Recover, a.Told = ProcDown, 0, true, backlogged(false, true)
			}, []Effect{downEff(16, impl, 1, "pod evicted", false), factsEff(17, impl, backlogged(false, true))}},
			link{NewSaved(64000, Saved{Effect: 14, Moved: true}), func(s *State) {
				i := &s.Issues[0]
				i.Pod, i.PodUID, i.Volume = "", "", ""
				i.Op.Frozen, i.Op.Target, i.Op.Phase, i.Op.Effect, i.Op.UnsavedTold = false, Target{}, PhaseReleasing, 18, true
				agentIn(s, impl).Told = backlogged(false, false)
				s.Pending = []Pending{{ID: 18, Kind: EffectReleasePod}}
			}, []Effect{
				targetEff(18, EffectReleasePod, 2, Target{}),
				tellEff(19, "unsaved:LEG-7:2", arch, issueKey, "its pod and volume went before a save"),
				factsEff(20, impl, backlogged(false, false)),
			}},
			link{NewReleased(65000, Released{Effect: 18, Outcome: ReleaseReleased}), func(s *State) {
				s.Issues[0].Op.Effect, s.Issues[0].Op.Phase = 0, PhaseReleased
				s.Pending = nil
			}, []Effect{slotEff(21, 5)}},
		),
		{
			name:    "a freeze that finds the pod evicted and its volume kept tells the owner once and drains until a pod holds the volume, then saves and releases it",
			control: "a kept volume with no live pod is released at once, though no good save covers its work",
			limits:  l,
			start:   park[2].state,
			steps: slices.Concat(kept, chain(kept[3].state,
				link{NewPodSeen(130000, PodSeen{Issue: issueKey, Pod: podName, PodUID: "uid-2", Volume: "vol-1"}), func(s *State) {
					s.Issues[0].Pod, s.Issues[0].PodUID = podName, "uid-2"
				}, nil},
				link{NewTick(243000), func(s *State) {
					op := &s.Issues[0].Op
					op.Target, op.Phase, op.Effect = Target{Pod: podName, PodUID: "uid-2", Volume: "vol-1"}, PhaseSaving, 21
					s.Pending = []Pending{{ID: 21, Kind: EffectSaveWork}}
				}, []Effect{targetEff(21, EffectSaveWork, 2, Target{Pod: podName, PodUID: "uid-2", Volume: "vol-1"}), alarmEff(22, 0)}},
				link{NewSaved(244000, Saved{Effect: 21, OK: true, Manifest: manifest1()}), func(s *State) {
					op := &s.Issues[0].Op
					op.Manifest, op.Attempts, op.Phase, op.Effect = manifest1(), 0, PhaseReleasing, 23
					s.Pending = []Pending{{ID: 23, Kind: EffectReleasePod}}
				}, []Effect{targetEff(23, EffectReleasePod, 2, Target{Pod: podName, PodUID: "uid-2", Volume: "vol-1"})}},
				link{NewReleased(245000, Released{Effect: 23, Outcome: ReleaseReleased}), func(s *State) {
					i := &s.Issues[0]
					i.Pod, i.PodUID, i.Volume = "", "", ""
					i.Op.Phase, i.Op.Effect = PhaseReleased, 0
					s.Pending = nil
				}, []Effect{slotEff(24, 5)}},
			)),
		},
		seq("a release that finds the pod gone and its volume kept releases the volume its good save covered",
			"a kept volume is never released while the op is releasing, so a park whose good save covered its work never gives its slot back",
			l, park[5].state,
			link{NewReleased(66000, Released{Effect: 20, Outcome: ReleaseMoved, Live: Target{Volume: "vol-1"}}), func(s *State) {
				i := &s.Issues[0]
				i.Pod, i.PodUID = "", ""
				i.Op.Frozen, i.Op.Target, i.Op.Effect = false, Target{Volume: "vol-1"}, 22
				agentIn(s, impl).Told = backlogged(false, false)
				s.Pending = []Pending{{ID: 22, Kind: EffectReleasePod}}
			}, []Effect{targetEff(22, EffectReleasePod, 2, Target{Volume: "vol-1"}), factsEff(23, impl, backlogged(false, false))}},
			link{NewReleased(67000, Released{Effect: 22, Outcome: ReleaseReleased}), func(s *State) {
				i := &s.Issues[0]
				i.Volume = ""
				i.Op.Phase, i.Op.Effect = PhaseReleased, 0
				s.Pending = nil
			}, []Effect{slotEff(24, 5)}},
		),
		{
			name:    "a thaw that finds the pod moved records the live pod, and the retry freezes that pod",
			control: "thawed reads no Moved, so the retry freezes the pod that is gone",
			limits:  l,
			start:   park[3].state,
			steps: slices.Concat(failedSave, chain(failedSave[0].state,
				link{NewThawed(66000, Thawed{Effect: 17, Moved: true, Live: target2()}), func(s *State) {
					i := &s.Issues[0]
					i.PodUID, i.Volume = "uid-2", "vol-2"
					i.Op.Frozen, i.Op.Effect, i.Op.Phase = false, 0, PhaseDraining
					agentIn(s, impl).Told = backlogged(true, false)
					s.Pending = nil
				}, []Effect{factsEff(18, impl, backlogged(true, false)), alarmEff(19, 125000)}},
				link{NewTick(125000), func(s *State) {
					op := &s.Issues[0].Op
					op.Phase, op.Target, op.Effect = PhaseFreezing, target2(), 20
					s.Pending = []Pending{{ID: 20, Kind: EffectFreezePod}}
				}, []Effect{targetEff(20, EffectFreezePod, 2, target2()), alarmEff(21, 0)}},
			)),
		},
		{
			name:    "a freeze that finds the pod moved after a new admission records the live pod and ends the park",
			control: "with Back set, a moved freeze records no live pod, so the issue names the pod that is gone",
			limits:  l,
			start:   park[2].state,
			steps: slices.Concat(back, chain(back[1].state,
				link{NewFrozen(63000, Frozen{Effect: 12, Moved: true, Live: target2()}), func(s *State) {
					i := &s.Issues[0]
					i.PodUID, i.Volume, i.Op = "uid-2", "vol-2", Op{}
					agentIn(s, impl).Told = readyFacts(1)
					s.Pending = nil
				}, []Effect{slotEff(15, 5), factsEff(16, impl, readyFacts(1))}},
			)),
		},
		seq("a release that finds the pod moved records the live pod, and the park saves and releases that pod",
			"released reads no moved outcome: it is a failed release, tried again on the pod that is gone",
			l, park[5].state,
			link{NewReleased(66000, Released{Effect: 20, Outcome: ReleaseMoved, Live: target2()}), func(s *State) {
				i := &s.Issues[0]
				i.PodUID, i.Volume = "uid-2", "vol-2"
				i.Op.Frozen, i.Op.Target, i.Op.Phase, i.Op.Effect = false, target2(), PhaseSaving, 22
				agentIn(s, impl).Told = backlogged(false, false)
				s.Pending = []Pending{{ID: 22, Kind: EffectSaveWork}}
			}, []Effect{targetEff(22, EffectSaveWork, 2, target2()), factsEff(23, impl, backlogged(false, false))}},
			link{NewSaved(67000, Saved{Effect: 22, OK: true, Manifest: manifest1()}), func(s *State) {
				s.Issues[0].Op.Phase, s.Issues[0].Op.Effect = PhaseReleasing, 24
				s.Pending = []Pending{{ID: 24, Kind: EffectReleasePod}}
			}, []Effect{targetEff(24, EffectReleasePod, 2, target2())}},
		),
		seq("a drift of the new pod's UID that names the old pod's kind before its restore is not kept, so no second replacement opens",
			"restored keeps the drift its pod reported before it, so a second replacement opens at dropped",
			l, replace[5].state,
			link{NewPodSeen(64500, PodSeen{Issue: issueKey, Pod: podName, PodUID: "uid-2", Volume: "vol-2"}), func(s *State) {
				i := &s.Issues[0]
				i.Pod, i.PodUID, i.Volume = podName, "uid-2", "vol-2"
			}, nil},
			link{NewDrift(64600, Drift{Issue: issueKey, PodUID: "uid-2", Kinds: []string{"enrollment"}}), func(s *State) {
				s.Issues[0].Drift = []string{"enrollment"}
			}, nil},
			link{NewRestored(65000, Restored{Effect: 22, OK: true, Pod: podName, PodUID: "uid-2", Volume: "vol-2"}), func(s *State) {
				i := &s.Issues[0]
				i.Drift = nil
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
		),
		seq("a replacement restoring when its issue went to backlog and back with a new admission gives the replaced allocation back at its drop",
			"dropped ends the op with no return_slot when the issue is back in the workflow, so allocation 5 is never given back",
			l, replace[5].state,
			link{issueFacts(64500, Backlog), func(s *State) {
				i := &s.Issues[0]
				i.Status, i.Admission, i.Epoch, i.Pod = Backlog, 0, 3, podName
				i.Op.Then, i.Op.Admission = OpPark, 5
				a := agentIn(s, impl)
				a.OwedSince, a.Told = 0, implFacts(1, func(f *Facts) { f.Recipient, f.Blocked = false, BlockedBacklog })
			}, []Effect{factsEff(24, impl, implFacts(1, func(f *Facts) { f.Recipient, f.Blocked = false, BlockedBacklog }))}},
			link{issueFacts(64600, Workflow), func(s *State) {
				s.Issues[0].Status, s.Issues[0].Epoch = Workflow, 4
				agentIn(s, impl).Told = implFacts(1, func(f *Facts) { f.Recipient = false })
			}, []Effect{factsEff(25, impl, implFacts(1, func(f *Facts) { f.Recipient = false }))}},
			link{NewAdmitted(64700, issueKey, 6), func(s *State) {
				s.Issues[0].Admission = 6
				a := agentIn(s, impl)
				a.OwedSince, a.Told = 64700, implFacts(1, nil)
			}, []Effect{factsEff(26, impl, implFacts(1, nil))}},
			link{NewRestored(65000, Restored{Effect: 22, OK: true, Pod: podName, PodUID: "uid-2", Volume: "vol-2"}), func(s *State) {
				i := &s.Issues[0]
				i.PodUID, i.Volume = "uid-2", "vol-2"
				i.Op.Phase, i.Op.Effect = PhaseDropping, 27
				a := agentIn(s, impl)
				a.Proc, a.Launch, a.Effect, a.Deadline, a.Mode, a.Told = ProcLaunching, 2, 28, 425000, ModeFile, implFacts(2, nil)
				s.Holds = []PodHold{{Pod: podName, Agent: impl, Launch: 2, Phase: HoldStarting}}
				s.Pending = []Pending{{ID: 27, Kind: EffectDropSaved}, {ID: 28, Kind: EffectStartSession}}
				s.LastSeq = 2
			}, []Effect{savedEff(27, EffectDropSaved, 2), implStart(28, 2, ModeFile, conv1(), ""), factsEff(29, impl, implFacts(2, nil)), alarmEff(30, 425000)}},
			link{NewDropped(66000, 27), func(s *State) {
				s.Issues[0].Op = Op{}
				s.Pending = []Pending{{ID: 28, Kind: EffectStartSession}}
			}, []Effect{slotEff(31, 5)}},
		),
		seq("a replacement restoring when its issue went to backlog opens the park at its drop, carrying the allocation, in the same epoch",
			"dropped opens the park with the issue's Admission, 0, so allocation 5 is never given back",
			l, replace[5].state,
			link{issueFacts(64500, Backlog), func(s *State) {
				i := &s.Issues[0]
				i.Status, i.Admission, i.Epoch, i.Pod = Backlog, 0, 3, podName
				i.Op.Then, i.Op.Admission = OpPark, 5
				a := agentIn(s, impl)
				a.OwedSince, a.Told = 0, implFacts(1, func(f *Facts) { f.Recipient, f.Blocked = false, BlockedBacklog })
			}, []Effect{factsEff(24, impl, implFacts(1, func(f *Facts) { f.Recipient, f.Blocked = false, BlockedBacklog }))}},
			link{NewRestored(65000, Restored{Effect: 22, OK: true, Pod: podName, PodUID: "uid-2", Volume: "vol-2"}), func(s *State) {
				i := &s.Issues[0]
				i.PodUID, i.Volume = "uid-2", "vol-2"
				i.Op.Phase, i.Op.Effect = PhaseDropping, 25
				s.Pending = []Pending{{ID: 25, Kind: EffectDropSaved}}
			}, []Effect{savedEff(25, EffectDropSaved, 2)}},
			link{NewDropped(66000, 25), func(s *State) {
				s.Issues[0].Op = Op{Kind: OpPark, Phase: PhaseSaving, Epoch: 3, Target: target2(), Admission: 5, Effect: 26, DrainBy: 1866000}
				s.Pending = []Pending{{ID: 26, Kind: EffectSaveWork}}
			}, []Effect{targetEff(26, EffectSaveWork, 3, target2())}},
		),
		seq("a park restoring when its issue goes back to backlog opens again at its drop and gives the new allocation back at its release",
			"issue_facts to backlog changes no park in restoring, so the drop ends it with the issue in backlog, its pod live and allocation 6 kept",
			l, park[8].state,
			link{issueFacts(68500, Backlog), func(s *State) {
				i := &s.Issues[0]
				i.Status, i.Admission, i.Epoch = Backlog, 0, 4
				i.Op.Then, i.Op.Admission = OpPark, 6
				a := agentIn(s, impl)
				a.OwedSince, a.Told = 0, implFacts(1, func(f *Facts) { f.Recipient, f.Blocked = false, BlockedBacklog })
			}, []Effect{factsEff(26, impl, implFacts(1, func(f *Facts) { f.Recipient, f.Blocked = false, BlockedBacklog }))}},
			link{NewRestored(69000, Restored{Effect: 25, OK: true, Pod: podName, PodUID: "uid-2", Volume: "vol-2"}), func(s *State) {
				i := &s.Issues[0]
				i.PodUID, i.Volume = "uid-2", "vol-2"
				i.Op.Phase, i.Op.Effect = PhaseDropping, 27
				s.Pending = []Pending{{ID: 27, Kind: EffectDropSaved}}
			}, []Effect{savedEff(27, EffectDropSaved, 2)}},
			link{NewDropped(70000, 27), func(s *State) {
				s.Issues[0].Op = Op{Kind: OpPark, Phase: PhaseSaving, Epoch: 4, Target: target2(), Admission: 6, Effect: 28, DrainBy: 1870000}
				s.Pending = []Pending{{ID: 28, Kind: EffectSaveWork}}
			}, []Effect{targetEff(28, EffectSaveWork, 4, target2())}},
			link{NewSaved(71000, Saved{Effect: 28, OK: true, Manifest: manifest1()}), func(s *State) {
				op := &s.Issues[0].Op
				op.Phase, op.Effect, op.Manifest = PhaseReleasing, 29, manifest1()
				s.Pending = []Pending{{ID: 29, Kind: EffectReleasePod}}
			}, []Effect{targetEff(29, EffectReleasePod, 4, target2())}},
			link{NewReleased(72000, Released{Effect: 29, Outcome: ReleaseReleased}), func(s *State) {
				i := &s.Issues[0]
				i.Pod, i.PodUID, i.Volume = "", "", ""
				i.Op.Phase, i.Op.Effect = PhaseReleased, 0
				s.Pending = nil
			}, []Effect{slotEff(30, 6)}},
		),
		seq("a closed issue moved to backlog parks its pod",
			"closed to backlog changes the Status only, so the closed issue's agents go unwanted and are stopped with no save",
			l, closedIssue,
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
		),
		seq("an issue known only through its pod that moves to backlog parks its pod",
			"only workflow and closed move to backlog through a park, so the agents of an issue with no status go unwanted and are stopped with no save",
			l, podSeenIssue,
			link{issueFacts(50000, Backlog), func(s *State) {
				i := &s.Issues[0]
				i.Status, i.Rank, i.Owners, i.Epoch = Backlog, 1, []string{arch}, 1
				i.Op = Op{Kind: OpPark, Phase: PhaseDraining, Epoch: 1, DrainBy: 1850000}
				agentIn(s, impl).Told = backlogged(true, false)
			}, []Effect{factsEff(10, impl, backlogged(true, false)), alarmEff(11, 1850000)}},
			link{NewWork(60000, impl, Work{Quiet: true}), func(s *State) {
				agentIn(s, impl).Work = Work{Quiet: true}
				op := &s.Issues[0].Op
				op.Phase, op.Target, op.Effect = PhaseFreezing, target1(), 12
				s.Pending = []Pending{{ID: 12, Kind: EffectFreezePod}}
			}, []Effect{podEff(12, EffectFreezePod, 1, false), alarmEff(13, 0)}},
		),
		seq("an issue first seen in backlog, with no allocation, no pod and no running agent, opens no park",
			"every move to backlog opens a park, so each backlog issue of a first boot sends a save and a release of nothing",
			l, State{},
			link{NewIssueFacts(1000, IssueFacts{Issue: issueKey, Status: Backlog, Rank: 1, Owners: []string{arch}}), func(s *State) {
				s.Issues = []Issue{{Key: issueKey, Status: Backlog, Rank: 1, Owners: []string{arch}, Epoch: 1}}
			}, nil},
		),
		seq("a park with a new admission waiting on its begun freeze, whose issue goes back to backlog, gives the replaced allocation back and goes on with the new one",
			"issue_facts to backlog leaves Back set, so the freeze's result ends the park with the issue in backlog, its pod live and allocation 6 never given back",
			l, back[1].state,
			link{issueFacts(62500, Backlog), func(s *State) {
				i := &s.Issues[0]
				i.Status, i.Admission, i.Epoch = Backlog, 0, 4
				i.Op.Admission, i.Op.Back = 6, false
				agentIn(s, impl).Told = backlogged(true, false)
			}, []Effect{slotEff(15, 5), factsEff(16, impl, backlogged(true, false))}},
			link{NewFrozen(63000, Frozen{Effect: 12, OK: true}), func(s *State) {
				op := &s.Issues[0].Op
				op.Frozen, op.Phase, op.Effect = true, PhaseSaving, 17
				agentIn(s, impl).Told = backlogged(true, true)
				s.Pending = []Pending{{ID: 17, Kind: EffectSaveWork}}
			}, []Effect{podEff(17, EffectSaveWork, 2, false), factsEff(18, impl, backlogged(true, true))}},
			link{NewSaved(64000, Saved{Effect: 17, Cause: "disk full"}), func(s *State) {
				op := &s.Issues[0].Op
				op.Effect, op.Attempts, op.Cause, op.RetryAt, op.Phase, op.SaveTold = 20, 1, "disk full", 124000, PhaseThawing, true
				s.Pending = []Pending{{ID: 20, Kind: EffectThawPod}}
			}, []Effect{tellEff(19, "save:LEG-7:2", arch, issueKey, "save failed: disk full"), podEff(20, EffectThawPod, 2, false)}},
		),
		seq("a Final save that fails twice tells the owner its work is unsaved once",
			"a failed Final save tells unsaved: at every failed try",
			l, park[5].state,
			link{NewReleased(66000, Released{Effect: 20, Outcome: ReleaseUnsaved}), func(s *State) {
				op := &s.Issues[0].Op
				op.Phase, op.Final, op.Effect = PhaseSaving, true, 22
				s.Pending = []Pending{{ID: 22, Kind: EffectSaveWork}}
			}, []Effect{podEff(22, EffectSaveWork, 2, true)}},
			link{NewSaved(67000, Saved{Effect: 22, Cause: "disk full"}), func(s *State) {
				op := &s.Issues[0].Op
				op.Effect, op.Attempts, op.Cause, op.RetryAt, op.Phase = 25, 1, "disk full", 127000, PhaseThawing
				op.SaveTold, op.UnsavedTold = true, true
				s.Pending = []Pending{{ID: 25, Kind: EffectThawPod}}
			}, []Effect{
				tellEff(23, "save:LEG-7:2", arch, issueKey, "save failed: disk full"),
				tellEff(24, "unsaved:LEG-7:2", arch, issueKey, "work written after the freeze is unsaved"),
				podEff(25, EffectThawPod, 2, false),
			}},
			link{NewThawed(68000, Thawed{Effect: 25}), func(s *State) {
				op := &s.Issues[0].Op
				op.Frozen, op.Effect, op.Phase = false, 0, PhaseDraining
				agentIn(s, impl).Told = backlogged(false, false)
				s.Pending = nil
			}, []Effect{factsEff(26, impl, backlogged(false, false)), alarmEff(27, 127000)}},
			link{NewTick(127000), func(s *State) {
				op := &s.Issues[0].Op
				op.Phase, op.Effect = PhaseSaving, 28
				s.Pending = []Pending{{ID: 28, Kind: EffectSaveWork}}
			}, []Effect{podEff(28, EffectSaveWork, 2, true), alarmEff(29, 0)}},
			link{NewSaved(128000, Saved{Effect: 28, Cause: "disk full"}), func(s *State) {
				op := &s.Issues[0].Op
				op.Effect, op.Attempts, op.RetryAt = 0, 2, 248000
				s.Pending = nil
			}, []Effect{alarmEff(30, 248000)}},
		),
		seq("a Final save after a failed release still tells the owner its work is unsaved",
			"the save: and unsaved: tells read the retry count, so the failed release's try silences the Final save's first failure",
			l, park[5].state,
			link{NewReleased(66000, Released{Effect: 20, Outcome: ReleaseFailed, Cause: "busy"}), func(s *State) {
				op := &s.Issues[0].Op
				op.Effect, op.Attempts, op.RetryAt = 0, 1, 126000
				s.Pending = nil
			}, []Effect{alarmEff(22, 126000)}},
			link{NewTick(126000), func(s *State) {
				s.Issues[0].Op.Effect = 23
				s.Pending = []Pending{{ID: 23, Kind: EffectReleasePod}}
			}, []Effect{podEff(23, EffectReleasePod, 2, false), alarmEff(24, 0)}},
			link{NewReleased(127000, Released{Effect: 23, Outcome: ReleaseUnsaved}), func(s *State) {
				op := &s.Issues[0].Op
				op.Phase, op.Final, op.Effect = PhaseSaving, true, 25
				s.Pending = []Pending{{ID: 25, Kind: EffectSaveWork}}
			}, []Effect{podEff(25, EffectSaveWork, 2, true)}},
			link{NewSaved(128000, Saved{Effect: 25, Cause: "disk full"}), func(s *State) {
				op := &s.Issues[0].Op
				op.Effect, op.Attempts, op.Cause, op.RetryAt, op.Phase = 28, 2, "disk full", 248000, PhaseThawing
				op.SaveTold, op.UnsavedTold = true, true
				s.Pending = []Pending{{ID: 28, Kind: EffectThawPod}}
			}, []Effect{
				tellEff(26, "save:LEG-7:2", arch, issueKey, "save failed: disk full"),
				tellEff(27, "unsaved:LEG-7:2", arch, issueKey, "work written after the freeze is unsaved"),
				podEff(28, EffectThawPod, 2, false),
			}},
		),
		seq("a failed freeze does not silence the first failed save, and a later failed save is not told again",
			"the save: tell reads the retry count, so the freeze's failed try silences the first failed save",
			l, park[2].state,
			link{NewFrozen(62000, Frozen{Effect: 12, Cause: "freeze unavailable"}), func(s *State) {
				op := &s.Issues[0].Op
				op.Effect, op.Attempts, op.Cause, op.RetryAt = 0, 1, "freeze unavailable", 122000
				s.Pending = nil
			}, []Effect{alarmEff(14, 122000)}},
			link{NewTick(122000), func(s *State) {
				s.Issues[0].Op.Effect = 15
				s.Pending = []Pending{{ID: 15, Kind: EffectFreezePod}}
			}, []Effect{podEff(15, EffectFreezePod, 2, false), alarmEff(16, 0)}},
			link{NewFrozen(123000, Frozen{Effect: 15, OK: true}), func(s *State) {
				op := &s.Issues[0].Op
				op.Frozen, op.Phase, op.Effect = true, PhaseSaving, 17
				agentIn(s, impl).Told = backlogged(true, true)
				s.Pending = []Pending{{ID: 17, Kind: EffectSaveWork}}
			}, []Effect{podEff(17, EffectSaveWork, 2, false), factsEff(18, impl, backlogged(true, true))}},
			link{NewSaved(124000, Saved{Effect: 17, Cause: "disk full"}), func(s *State) {
				op := &s.Issues[0].Op
				op.Effect, op.Attempts, op.Cause, op.RetryAt, op.Phase, op.SaveTold = 20, 2, "disk full", 244000, PhaseThawing, true
				s.Pending = []Pending{{ID: 20, Kind: EffectThawPod}}
			}, []Effect{tellEff(19, "save:LEG-7:2", arch, issueKey, "save failed: disk full"), podEff(20, EffectThawPod, 2, false)}},
			link{NewThawed(125000, Thawed{Effect: 20}), func(s *State) {
				op := &s.Issues[0].Op
				op.Frozen, op.Effect, op.Phase = false, 0, PhaseDraining
				agentIn(s, impl).Told = backlogged(true, false)
				s.Pending = nil
			}, []Effect{factsEff(21, impl, backlogged(true, false)), alarmEff(22, 244000)}},
			link{NewTick(244000), func(s *State) {
				op := &s.Issues[0].Op
				op.Phase, op.Effect = PhaseFreezing, 23
				s.Pending = []Pending{{ID: 23, Kind: EffectFreezePod}}
			}, []Effect{podEff(23, EffectFreezePod, 2, false), alarmEff(24, 0)}},
			link{NewFrozen(245000, Frozen{Effect: 23, OK: true}), func(s *State) {
				op := &s.Issues[0].Op
				op.Frozen, op.Phase, op.Effect = true, PhaseSaving, 25
				agentIn(s, impl).Told = backlogged(true, true)
				s.Pending = []Pending{{ID: 25, Kind: EffectSaveWork}}
			}, []Effect{podEff(25, EffectSaveWork, 2, false), factsEff(26, impl, backlogged(true, true))}},
			link{NewSaved(246000, Saved{Effect: 25, Cause: "disk full"}), func(s *State) {
				op := &s.Issues[0].Op
				op.Effect, op.Attempts, op.RetryAt, op.Phase = 27, 3, 486000, PhaseThawing
				s.Pending = []Pending{{ID: 27, Kind: EffectThawPod}}
			}, []Effect{podEff(27, EffectThawPod, 2, false)}},
		),
		seq("a released park of a closed issue restores the pod only once the reopened issue is admitted, and its retro agent starts once the drop begins",
			"a retro want of a closed issue ends its released park through a restore, so a closed issue starts an agent",
			l, park[6].state,
			link{issueFacts(67000, Closed), func(s *State) {
				i := &s.Issues[0]
				i.Status, i.Pod = Closed, podName
				agentIn(s, impl).Told = implFacts(1, func(f *Facts) { f.Recipient = false })
			}, []Effect{factsEff(24, impl, implFacts(1, func(f *Facts) { f.Recipient = false }))}},
			link{desire(68000, impl, "implementer", []Want{{Reason: ReasonRetro, Ref: "retro"}}), func(s *State) {
				agentIn(s, impl).Wants = []Want{{Reason: ReasonRetro, Ref: "retro"}}
			}, nil},
			link{issueFacts(69000, Workflow), func(s *State) {
				s.Issues[0].Status = Workflow
				agentIn(s, impl).OwedSince = 69000
			}, nil},
			link{NewAdmitted(70000, issueKey, 6), func(s *State) {
				i := &s.Issues[0]
				i.Admission, i.Op.Phase, i.Op.Effect = 6, PhaseRestoring, 25
				s.Pending = []Pending{{ID: 25, Kind: EffectRestoreWork}}
			}, []Effect{savedEff(25, EffectRestoreWork, 2)}},
			link{NewRestored(71000, Restored{Effect: 25, OK: true, Pod: podName, PodUID: "uid-2", Volume: "vol-2"}), func(s *State) {
				i := &s.Issues[0]
				i.PodUID, i.Volume = "uid-2", "vol-2"
				i.Op.Phase, i.Op.Effect = PhaseDropping, 26
				a := agentIn(s, impl)
				a.Proc, a.Launch, a.Effect, a.Deadline, a.Mode = ProcLaunching, 2, 27, 431000, ModeFile
				a.Told = implFacts(2, func(f *Facts) { f.Recipient = false })
				s.Holds = []PodHold{{Pod: podName, Agent: impl, Launch: 2, Phase: HoldStarting}}
				s.Pending = []Pending{{ID: 26, Kind: EffectDropSaved}, {ID: 27, Kind: EffectStartSession}}
				s.LastSeq = 2
			}, []Effect{
				savedEff(26, EffectDropSaved, 2), implStart(27, 2, ModeFile, conv1(), ""),
				factsEff(28, impl, implFacts(2, func(f *Facts) { f.Recipient = false })), alarmEff(29, 431000),
			}},
			link{NewDropped(72000, 26), func(s *State) {
				s.Issues[0].Op = Op{}
				agentIn(s, impl).Told = implFacts(2, nil)
				s.Pending = []Pending{{ID: 27, Kind: EffectStartSession}}
			}, []Effect{factsEff(30, impl, implFacts(2, nil))}},
		),
		seq("a save that finds the pod moved after a new admission records the live pod and ends the park",
			"with Back set, a moved save records no live pod, so the park thaws the pod that is gone",
			l, park[3].state,
			link{NewBegin(62500, 14), func(s *State) { s.Pending[0].Begun = true }, nil},
			link{issueFacts(63000, Workflow), func(s *State) {
				s.Issues[0].Status, s.Issues[0].Epoch = Workflow, 3
				agentIn(s, impl).Told = implFacts(1, func(f *Facts) { f.Ready, f.Recipient, f.Frozen = true, false, true })
			}, []Effect{factsEff(16, impl, implFacts(1, func(f *Facts) { f.Ready, f.Recipient, f.Frozen = true, false, true }))}},
			link{NewAdmitted(63500, issueKey, 6), func(s *State) {
				s.Issues[0].Admission, s.Issues[0].Op.Back = 6, true
				s.Pending[0].Cancel = true
			}, nil},
			link{NewSaved(64000, Saved{Effect: 14, Moved: true, Live: target2()}), func(s *State) {
				i := &s.Issues[0]
				i.PodUID, i.Volume, i.Op = "uid-2", "vol-2", Op{}
				agentIn(s, impl).Told = readyFacts(1)
				s.Pending = nil
			}, []Effect{slotEff(17, 5), factsEff(18, impl, readyFacts(1))}},
		),
		seq("a release that finds the pod moved after a new admission records the live pod, ends the park and starts the agent there",
			"with Back set, a moved release records no live pod, so the park thaws the pod that is gone",
			l, park[5].state,
			link{NewBegin(65500, 20), func(s *State) { s.Pending[0].Begun = true }, nil},
			link{issueFacts(66000, Workflow), func(s *State) {
				s.Issues[0].Status, s.Issues[0].Epoch = Workflow, 3
				agentIn(s, impl).Told = implFacts(1, func(f *Facts) { f.Recipient, f.Frozen = false, true })
			}, []Effect{factsEff(22, impl, implFacts(1, func(f *Facts) { f.Recipient, f.Frozen = false, true }))}},
			link{NewAdmitted(66500, issueKey, 6), func(s *State) {
				s.Issues[0].Admission, s.Issues[0].Op.Back = 6, true
				agentIn(s, impl).OwedSince = 66500
				s.Pending[0].Cancel = true
			}, nil},
			link{NewReleased(67000, Released{Effect: 20, Outcome: ReleaseMoved, Live: target2()}), func(s *State) {
				i := &s.Issues[0]
				i.PodUID, i.Volume, i.Op = "uid-2", "vol-2", Op{}
				a := agentIn(s, impl)
				a.Proc, a.Launch, a.Effect, a.Deadline, a.Mode, a.Told = ProcLaunching, 2, 24, 427000, ModeFile, implFacts(2, nil)
				s.Holds = []PodHold{{Pod: podName, Agent: impl, Launch: 2, Phase: HoldStarting}}
				s.Pending = []Pending{{ID: 24, Kind: EffectStartSession}}
				s.LastSeq = 2
			}, []Effect{slotEff(23, 5), implStart(24, 2, ModeFile, conv1(), ""), factsEff(25, impl, implFacts(2, nil)), alarmEff(26, 427000)}},
		),
		{
			name:    "a thaw that finds the pod moved after a new admission records the live pod and ends the park",
			control: "with Back set, a moved thaw records no live pod, so the issue names the pod that is gone",
			limits:  l,
			start:   park[2].state,
			steps: slices.Concat(back, chain(back[1].state,
				link{NewFrozen(63000, Frozen{Effect: 12, OK: true}), func(s *State) {
					op := &s.Issues[0].Op
					op.Effect, op.Frozen, op.Phase = 15, true, PhaseThawing
					agentIn(s, impl).Told = implFacts(1, func(f *Facts) { f.Ready, f.Recipient, f.Frozen = true, false, true })
					s.Pending = []Pending{{ID: 15, Kind: EffectThawPod}}
				}, []Effect{podEff(15, EffectThawPod, 2, false), factsEff(16, impl, implFacts(1, func(f *Facts) { f.Ready, f.Recipient, f.Frozen = true, false, true }))}},
				link{NewThawed(64000, Thawed{Effect: 15, Moved: true, Live: target2()}), func(s *State) {
					i := &s.Issues[0]
					i.PodUID, i.Volume, i.Op = "uid-2", "vol-2", Op{}
					agentIn(s, impl).Told = readyFacts(1)
					s.Pending = nil
				}, []Effect{slotEff(17, 5), factsEff(18, impl, readyFacts(1))}},
			)),
		},
		seq("a kept volume is never released and its slot never given back by retries alone, past OpRetryMax and long after",
			"a kept volume is released once its retries reach the backoff's cap, with no good save of it",
			l, kept[3].state,
			link{NewTick(243000), func(s *State) {
				s.Issues[0].Op.Phase, s.Issues[0].Op.Effect = PhaseSaving, 21
				s.Pending = []Pending{{ID: 21, Kind: EffectSaveWork}}
			}, []Effect{targetEff(21, EffectSaveWork, 2, Target{Volume: "vol-1"}), alarmEff(22, 0)}},
			link{NewSaved(244000, Saved{Effect: 21, Moved: true, Live: Target{Volume: "vol-1"}}), func(s *State) {
				op := &s.Issues[0].Op
				op.Phase, op.Effect, op.Attempts, op.RetryAt = PhaseDraining, 0, 3, 484000
				s.Pending = nil
			}, []Effect{alarmEff(23, 484000)}},
			link{NewTick(484000), func(s *State) {
				s.Issues[0].Op.Phase, s.Issues[0].Op.Effect = PhaseSaving, 24
				s.Pending = []Pending{{ID: 24, Kind: EffectSaveWork}}
			}, []Effect{targetEff(24, EffectSaveWork, 2, Target{Volume: "vol-1"}), alarmEff(25, 0)}},
			link{NewSaved(485000, Saved{Effect: 24, Moved: true, Live: Target{Volume: "vol-1"}}), func(s *State) {
				op := &s.Issues[0].Op
				op.Phase, op.Effect, op.Attempts, op.RetryAt = PhaseDraining, 0, 4, 965000
				s.Pending = nil
			}, []Effect{alarmEff(26, 965000)}},
			link{NewTick(965000), func(s *State) {
				s.Issues[0].Op.Phase, s.Issues[0].Op.Effect = PhaseSaving, 27
				s.Pending = []Pending{{ID: 27, Kind: EffectSaveWork}}
			}, []Effect{targetEff(27, EffectSaveWork, 2, Target{Volume: "vol-1"}), alarmEff(28, 0)}},
			link{NewSaved(966000, Saved{Effect: 27, Moved: true, Live: Target{Volume: "vol-1"}}), func(s *State) {
				op := &s.Issues[0].Op
				op.Phase, op.Effect, op.Attempts, op.RetryAt = PhaseDraining, 0, 5, 1566000
				s.Pending = nil
			}, []Effect{alarmEff(29, 1566000)}},
			link{NewTick(7566000), func(s *State) {
				s.Issues[0].Op.Phase, s.Issues[0].Op.Effect = PhaseSaving, 30
				s.Pending = []Pending{{ID: 30, Kind: EffectSaveWork}}
			}, []Effect{targetEff(30, EffectSaveWork, 2, Target{Volume: "vol-1"}), alarmEff(31, 0)}},
		),
		seq("release_kept releases a kept volume, tells the owner once that its work is lost, and the release gives the slot back",
			"release_kept releases the kept volume with no word to the owner that its unsaved work is lost",
			l, kept[3].state,
			link{NewReleaseKept(124000, issueKey, "operator"), func(s *State) {
				op := &s.Issues[0].Op
				op.Target, op.Phase, op.Effect, op.UnsavedTold = Target{Volume: "vol-1"}, PhaseReleasing, 21, true
				s.Pending = []Pending{{ID: 21, Kind: EffectReleasePod}}
			}, []Effect{
				targetEff(21, EffectReleasePod, 2, Target{Volume: "vol-1"}),
				tellEff(22, "unsaved:LEG-7:2", arch, issueKey, "work on the kept volume released unsaved by operator"),
				alarmEff(23, 0),
			}},
			link{NewReleaseKept(125000, issueKey, "operator"), nil, nil},
			link{NewReleased(126000, Released{Effect: 21, Outcome: ReleaseFailed, Cause: "busy"}), func(s *State) {
				op := &s.Issues[0].Op
				op.Effect, op.Attempts, op.RetryAt = 0, 3, 366000
				s.Pending = nil
			}, []Effect{alarmEff(24, 366000)}},
			link{NewReleaseKept(127000, issueKey, "operator"), nil, nil},
			link{NewTick(366000), func(s *State) {
				s.Issues[0].Op.Effect = 25
				s.Pending = []Pending{{ID: 25, Kind: EffectReleasePod}}
			}, []Effect{targetEff(25, EffectReleasePod, 2, Target{Volume: "vol-1"}), alarmEff(26, 0)}},
			link{NewReleased(367000, Released{Effect: 25, Outcome: ReleaseReleased}), func(s *State) {
				i := &s.Issues[0]
				i.Volume = ""
				i.Op.Phase, i.Op.Effect = PhaseReleased, 0
				s.Pending = nil
			}, []Effect{slotEff(27, 5)}},
		),
		seq("release_kept of a park that keeps no volume changes nothing",
			"release_kept releases any operation with no effect in flight, so a park draining a live pod releases it unsaved",
			l, park[0].state,
			link{NewReleaseKept(51000, issueKey, "operator"), nil, nil},
		),
		seq("release_kept of a kept volume whose save is in flight changes nothing",
			"release_kept reads no effect in flight, so a kept volume's release races the save under way",
			l, kept[2].state,
			link{NewReleaseKept(122500, issueKey, "operator"), nil, nil},
		),
		seq("a release that finds the pod gone and another volume kept keeps that volume, which no save covered, until a save of it, then releases it",
			"a releasing op takes its good save as cover for whatever volume it finds, so a volume no save covered is released",
			l, park[5].state,
			link{NewReleased(66000, Released{Effect: 20, Outcome: ReleaseMoved, Live: Target{Volume: "vol-2"}}), func(s *State) {
				i := &s.Issues[0]
				i.Pod, i.PodUID, i.Volume = "", "", "vol-2"
				op := &i.Op
				op.Frozen, op.Effect, op.Attempts, op.RetryAt, op.Phase, op.SaveTold = false, 0, 1, 126000, PhaseDraining, true
				agentIn(s, impl).Told = backlogged(false, false)
				s.Pending = nil
			}, []Effect{
				tellEff(22, "save:LEG-7:2", arch, issueKey, "save failed: no live pod holds its volume"),
				factsEff(23, impl, backlogged(false, false)), alarmEff(24, 126000),
			}},
			link{NewTick(126000), func(s *State) {
				op := &s.Issues[0].Op
				op.Target, op.Phase, op.Effect = Target{Volume: "vol-2"}, PhaseSaving, 25
				s.Pending = []Pending{{ID: 25, Kind: EffectSaveWork}}
			}, []Effect{targetEff(25, EffectSaveWork, 2, Target{Volume: "vol-2"}), alarmEff(26, 0)}},
			link{NewSaved(127000, Saved{Effect: 25, OK: true, Manifest: []SavedCopy{{Ref: "refs/legion/LEG-7/2", Commit: "c2"}}}), func(s *State) {
				op := &s.Issues[0].Op
				op.Manifest, op.Attempts, op.Phase, op.Effect = []SavedCopy{{Ref: "refs/legion/LEG-7/2", Commit: "c2"}}, 0, PhaseReleasing, 27
				s.Pending = []Pending{{ID: 27, Kind: EffectReleasePod}}
			}, []Effect{targetEff(27, EffectReleasePod, 2, Target{Volume: "vol-2"})}},
			link{NewReleased(128000, Released{Effect: 27, Outcome: ReleaseReleased}), func(s *State) {
				i := &s.Issues[0]
				i.Volume = ""
				i.Op.Phase, i.Op.Effect = PhaseReleased, 0
				s.Pending = nil
			}, []Effect{slotEff(28, 5)}},
		),
		seq("release_kept of a volume whose newer work no save covered tells the owner, though an older save left a manifest",
			"release_kept reads any manifest as cover, so the work written after the last good save is released with no word to the owner",
			l, park[5].state,
			link{NewReleased(66000, Released{Effect: 20, Outcome: ReleaseUnsaved}), func(s *State) {
				op := &s.Issues[0].Op
				op.Phase, op.Final, op.Effect = PhaseSaving, true, 22
				s.Pending = []Pending{{ID: 22, Kind: EffectSaveWork}}
			}, []Effect{podEff(22, EffectSaveWork, 2, true)}},
			link{NewSaved(67000, Saved{Effect: 22, Moved: true, Live: Target{Volume: "vol-1"}}), func(s *State) {
				i := &s.Issues[0]
				i.Pod, i.PodUID = "", ""
				op := &i.Op
				op.Frozen, op.Effect, op.Attempts, op.RetryAt, op.Phase, op.SaveTold = false, 0, 1, 127000, PhaseDraining, true
				agentIn(s, impl).Told = backlogged(false, false)
				s.Pending = nil
			}, []Effect{
				tellEff(23, "save:LEG-7:2", arch, issueKey, "save failed: no live pod holds its volume"),
				factsEff(24, impl, backlogged(false, false)), alarmEff(25, 127000),
			}},
			link{NewReleaseKept(68000, issueKey, "controller"), func(s *State) {
				op := &s.Issues[0].Op
				op.Target, op.Phase, op.Effect, op.UnsavedTold = Target{Volume: "vol-1"}, PhaseReleasing, 26, true
				s.Pending = []Pending{{ID: 26, Kind: EffectReleasePod}}
			}, []Effect{
				targetEff(26, EffectReleasePod, 2, Target{Volume: "vol-1"}),
				tellEff(27, "unsaved:LEG-7:2", arch, issueKey, "work on the kept volume released unsaved by controller"),
				alarmEff(28, 0),
			}},
			link{NewReleased(69000, Released{Effect: 26, Outcome: ReleaseReleased}), func(s *State) {
				i := &s.Issues[0]
				i.Volume = ""
				i.Op.Phase, i.Op.Effect = PhaseReleased, 0
				s.Pending = nil
			}, []Effect{slotEff(29, 5), alarmEff(30, 127000)}},
		),
		seq("release_kept of a kept volume still releases it after issue_facts names the pod again, with no live pod",
			"the kept test reads the pod's name, which issue_facts sets with no live pod, so release_kept is refused",
			l, kept[1].state,
			link{issueFacts(63000, Backlog), func(s *State) { s.Issues[0].Pod = podName }, nil},
			link{NewReleaseKept(64000, issueKey, "operator"), func(s *State) {
				op := &s.Issues[0].Op
				op.Target, op.Phase, op.Effect, op.UnsavedTold = Target{Volume: "vol-1"}, PhaseReleasing, 18, true
				s.Pending = []Pending{{ID: 18, Kind: EffectReleasePod}}
			}, []Effect{
				targetEff(18, EffectReleasePod, 2, Target{Volume: "vol-1"}),
				tellEff(19, "unsaved:LEG-7:2", arch, issueKey, "work on the kept volume released unsaved by operator"),
				alarmEff(20, 0),
			}},
		),
	}
}

// replacingNot is the ready implementer's facts while its issue, back in the workflow, waits for
// the park to end: ready, neither sendable nor a recipient.
func replacingNot() Facts {
	return implFacts(1, func(f *Facts) { f.Ready, f.Recipient = true, false })
}

// desiredBeforeIssue is the implementer desired before any fact of its issue came: down, owed to the
// operator.
func desiredBeforeIssue() State {
	a := implAgent()
	a.Told = Facts{Owner: ownerOperator, Role: "implementer"}
	return State{Now: 1000, LastEffect: 1, Agents: []Agent{a}}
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
