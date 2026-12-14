package sessions

import (
	"strconv"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

func lifecycleSequences() []sequence {
	l := Defaults()
	issueOnly := State{Issues: []Issue{workflowIssue()}}
	convS1 := Conversation{Session: "s1", Profile: "p1", Born: 1500}
	refusedTo := func(fact, why string, inPlace bool) []link {
		return []link{{refused(2000, 1, fact, ""), func(s *State) {
			a := agentIn(s, impl)
			a.Launch, a.Effect, a.Deadline, a.Mode, a.Recover, a.InPlaceOfResume = 2, 4, 362000, ModeFresh, true, inPlace
			a.Abandoned, a.AbandonedWhy, a.Conversation, a.Told = conv1(), why, Conversation{}, implFacts(2, nil)
			s.Holds = []PodHold{{Pod: podName, Agent: impl, Launch: 2, Phase: HoldStarting}}
			s.Pending = []Pending{{ID: 4, Kind: EffectStartSession}}
			s.LastSeq = 2
		}, []Effect{
			startEff(4, StartSession{Agent: impl, Launch: 2, Issue: issueKey, Role: "implementer", Pod: podName, Mode: ModeFresh,
				FreshWhy: why, InPlaceOfResume: inPlace}),
			factsEff(5, impl, implFacts(2, nil)), alarmEff(6, 362000),
		}}}
	}
	failedBy := func(fact, cause string) []link {
		return []link{{refused(2000, 1, fact, "the start said why"), func(s *State) {
			a := agentIn(s, impl)
			a.Proc, a.Effect, a.Deadline, a.Recover = ProcFailed, 0, 0, true
			a.Failure, a.FailureText = cause, "the start said why"
			a.Told = implFacts(1, func(f *Facts) { f.Recipient = false })
			s.Holds, s.Pending = nil, nil
		}, []Effect{
			tellEff(4, "failed:LEG-7/implementer:1", arch, issueKey, cause),
			factsEff(5, impl, implFacts(1, func(f *Facts) { f.Recipient = false })), alarmEff(6, 0),
		}}}
	}
	probedLater := func(fact string) link {
		return link{refused(2000, 1, fact, ""), func(s *State) {
			a := agentIn(s, impl)
			a.Proc, a.Effect, a.Deadline, a.Recover, a.RetryAt = ProcDown, 0, 0, true, 32000
			s.Holds, s.Pending = nil, nil
		}, []Effect{alarmEff(4, 32000)}}
	}
	byAgent := seq("a lookup the launcher cannot make resumes by agent, and a second one goes fresh",
		"launchMode reads no ByAgentLaunch, so a by-agent resume that failed is tried by agent again",
		l, launched(convS1, ModeByID),
		link{refused(2000, 1, FactLookupUnavailable, ""), func(s *State) {
			a := agentIn(s, impl)
			a.LookupUnavailable, a.Launch, a.Effect, a.Deadline, a.Mode, a.ByAgentLaunch, a.Recover = true, 2, 4, 362000, ModeByAgent, 2, true
			a.Told = implFacts(2, nil)
			s.Holds = []PodHold{{Pod: podName, Agent: impl, Launch: 2, Phase: HoldStarting}}
			s.Pending = []Pending{{ID: 4, Kind: EffectStartSession}}
			s.LastSeq = 2
		}, []Effect{implStart(4, 2, ModeByAgent, convS1, ""), factsEff(5, impl, implFacts(2, nil)), alarmEff(6, 362000)}},
		link{refused(3000, 4, FactLookupUnavailable, ""), func(s *State) {
			a := agentIn(s, impl)
			a.Launch, a.Effect, a.Deadline, a.Mode = 3, 7, 363000, ModeFresh
			a.Abandoned, a.AbandonedWhy, a.Conversation, a.Told = convS1, "not_resumed_by_id", Conversation{}, implFacts(3, nil)
			s.Holds = []PodHold{{Pod: podName, Agent: impl, Launch: 3, Phase: HoldStarting}}
			s.Pending = []Pending{{ID: 7, Kind: EffectStartSession}}
			s.LastSeq = 3
		}, []Effect{implStart(7, 3, ModeFresh, Conversation{}, "not_resumed_by_id"), factsEff(8, impl, implFacts(3, nil)), alarmEff(9, 363000)}},
	)
	byAgentLaunched := byAgent.steps[0].state
	controllerLaunching := func() State {
		a := controllerAgent()
		a.Proc, a.Launch, a.Effect, a.Deadline, a.Mode, a.OwedSince = ProcLaunching, 1, 1, 361000, ModeSpawn, 1000
		a.Told = ctlFacts(1, nil)
		return State{Now: 1000, Alarm: 361000, LastEffect: 3, LastSeq: 1, Agents: []Agent{a},
			Pending: []Pending{{ID: 1, Kind: EffectStartSession}}}
	}
	ctlFailed := func(at, retryAt core.Time, start core.EffectID, launch int64) link {
		return link{refused(at, start, FactNamesHeld, "x"), func(s *State) {
			a := agentIn(s, ctlKey)
			a.Proc, a.Effect, a.Deadline, a.Recover = ProcFailed, 0, 0, true
			a.Failure, a.FailureText, a.RetryAt = "session_conflict", "x", retryAt
			a.Told = ctlFacts(launch, func(f *Facts) { f.Recipient = false })
			s.Pending = nil
		}, []Effect{
			tellEff(start+3, "failed:controller:"+strconv.FormatInt(launch, 10), "operator", "", "session_conflict"),
			factsEff(start+4, ctlKey, ctlFacts(launch, func(f *Facts) { f.Recipient = false })),
			alarmEff(start+5, retryAt),
		}}
	}
	ctlRetried := func(at, deadline core.Time, last core.EffectID, launch, retries int64) link {
		return link{NewTick(at), func(s *State) {
			a := agentIn(s, ctlKey)
			a.Proc, a.Launch, a.Effect, a.Deadline, a.Retries = ProcLaunching, launch, last+1, deadline, retries
			a.Failure, a.FailureText, a.RetryAt = "", "", 0
			a.Told = ctlFacts(launch, nil)
			s.Pending = []Pending{{ID: last + 1, Kind: EffectStartSession}}
			s.LastSeq = launch
		}, []Effect{ctlStart(last+1, launch), factsEff(last+2, ctlKey, ctlFacts(launch, nil)), alarmEff(last+3, deadline)}}
	}
	return []sequence{
		seq("a desired agent launches, spawns, registers and comes up ready, and its pod's load ends",
			"ready emits no up, so the delivery core never learns the session is up",
			l, issueOnly,
			link{desire(1000, impl, "implementer", stepWant()), func(s *State) { *s = launched(Conversation{}, ModeSpawn) },
				[]Effect{implStart(1, 1, ModeSpawn, Conversation{}, ""), factsEff(2, impl, implFacts(1, nil)), alarmEff(3, 361000)}},
			link{NewSpawned(2000, Spawned{Effect: 1, Pod: podName, PodUID: "uid-1"}), func(s *State) {
				a := agentIn(s, impl)
				a.Proc, a.Pod = ProcBooting, podName
				s.Holds[0].Phase, s.Holds[0].Until = HoldLoading, 122000
				s.Pending = nil
			}, []Effect{alarmEff(4, 122000)}},
			link{NewRegistered(3000, Registered{Agent: impl, Launch: 1, Session: "s1", File: "f1", Profile: "p1", Plugin: 50, Born: 1500}), func(s *State) {
				a := agentIn(s, impl)
				a.Proc, a.Deadline, a.Plugin, a.Conversation = ProcRegistered, 363000, 50, conv1()
				s.Holds[0].Phase, s.Holds[0].Until = HoldSettling, 33000
			}, []Effect{alarmEff(5, 33000)}},
			link{NewReady(4000, impl, 1), func(s *State) {
				a := agentIn(s, impl)
				a.Proc, a.Deadline, a.OwedSince, a.Told = ProcReady, 0, 0, readyFacts(1)
			}, []Effect{upEff(6, impl, 1, ""), readyEff(7, impl, 1), factsEff(8, impl, readyFacts(1))}},
			link{NewTick(33000), func(s *State) { s.Holds = nil }, []Effect{alarmEff(9, 0)}},
		),
		seq("a registration before the spawn result moves the agent and its hold, and the late spawn records only the pod",
			"registered takes only a booting agent, so a registration before the spawn result is dropped",
			l, launched(Conversation{}, ModeSpawn),
			link{NewRegistered(3000, Registered{Agent: impl, Launch: 1, Session: "s1", File: "f1", Profile: "p1", Plugin: 50, Born: 1500}), func(s *State) {
				a := agentIn(s, impl)
				a.Proc, a.Deadline, a.Plugin, a.Conversation = ProcRegistered, 363000, 50, conv1()
				s.Holds[0].Phase, s.Holds[0].Until = HoldSettling, 33000
			}, []Effect{alarmEff(4, 33000)}},
			link{NewSpawned(3500, Spawned{Effect: 1, Pod: podName, PodUID: "uid-1"}), func(s *State) {
				agentIn(s, impl).Pod = podName
				s.Pending = nil
			}, nil},
			link{NewReady(4000, impl, 1), func(s *State) {
				a := agentIn(s, impl)
				a.Proc, a.Deadline, a.OwedSince, a.Told = ProcReady, 0, 0, readyFacts(1)
			}, []Effect{upEff(5, impl, 1, ""), readyEff(6, impl, 1), factsEff(7, impl, readyFacts(1))}},
		),
		seq("a session the store lost is started fresh at once, its conversation abandoned",
			"session_missing is charged as a refused start, so the relaunch waits its backoff and resumes the lost session",
			l, launched(conv1(), ModeFile), refusedTo(FactSessionMissing, "gone", false)...),
		seq("a resume directory the start cannot show is started fresh in place of the resume",
			"resume_directory_unknown leaves InPlaceOfResume unset, so the fresh launch installs no plugin pair for the resume it replaces",
			l, launched(conv1(), ModeFile), refusedTo(FactResumeDirectoryUnknown, "resume_directory_unknown", true)...),
		byAgent,
		seq("a resume by agent that registers another session is stopped uncharged and started fresh",
			"register_refused of another_session charges the launch, so a by-agent resume counts against the launch limit",
			l, byAgentLaunched,
			link{NewSpawned(2500, Spawned{Effect: 4, Pod: podName, PodUID: "uid-1"}), func(s *State) {
				a := agentIn(s, impl)
				a.Proc, a.Pod = ProcBooting, podName
				s.Holds[0].Phase, s.Holds[0].Until = HoldLoading, 122500
				s.Pending = nil
			}, []Effect{alarmEff(7, 122500)}},
			link{NewRegisterRefused(3000, RegisterRefused{Agent: impl, Launch: 2, Cause: RefusedAnotherSession}), func(s *State) {
				a := agentIn(s, impl)
				a.Proc, a.Effect, a.Deadline, a.StopWhy = ProcStopping, 8, 13000, "resume by id gave another session"
				a.Fresh, a.FreshWhy = true, "not_resumed_by_id"
				s.Holds = nil
				s.Pending = []Pending{{ID: 8, Kind: EffectStopSession}}
			}, []Effect{stopEff(8, impl, 2, "resume by id gave another session"), downEff(9, impl, 2, "", false), alarmEff(10, 13000)}},
			link{NewStopped(4000, 8, StopStopped), func(s *State) {
				a := agentIn(s, impl)
				a.Proc, a.Launch, a.Effect, a.Deadline, a.StopWhy, a.Mode = ProcLaunching, 3, 11, 364000, "", ModeFresh
				a.Fresh, a.FreshWhy = false, ""
				a.Abandoned, a.AbandonedWhy, a.Conversation, a.Told = Conversation{Session: "s1", Profile: "p1", Born: 1500}, "not_resumed_by_id", Conversation{}, implFacts(3, nil)
				s.Holds = []PodHold{{Pod: podName, Agent: impl, Launch: 3, Phase: HoldStarting}}
				s.Pending = []Pending{{ID: 11, Kind: EffectStartSession}}
				s.LastSeq = 3
			}, []Effect{implStart(11, 3, ModeFresh, Conversation{}, "not_resumed_by_id"), factsEff(12, impl, implFacts(3, nil)), alarmEff(13, 364000)}},
		),
		seq("a Claude agent whose role profile changed since its conversation starts fresh",
			"launchMode reads no profile, so a Claude agent resumes a transcript of another role profile",
			l, issueOnly,
			link{NewDesired(1000, Desired{Agent: impl, Issue: issueKey, Role: "implementer", Backend: "claude", Profile: "p2", Wants: stepWant(), Kept: conv1()}), func(s *State) {
				a := implAgent()
				a.Backend, a.Profile = "claude", "p2"
				a.Proc, a.Launch, a.Effect, a.Deadline, a.Mode, a.OwedSince = ProcLaunching, 1, 1, 361000, ModeFresh, 1000
				a.Abandoned, a.AbandonedWhy, a.Told = conv1(), "profile_changed", implFacts(1, nil)
				s.Agents = []Agent{a}
				s.Holds = []PodHold{{Pod: podName, Agent: impl, Launch: 1, Phase: HoldStarting}}
				s.Pending = []Pending{{ID: 1, Kind: EffectStartSession}}
				s.LastSeq = 1
			}, []Effect{implStart(1, 1, ModeFresh, Conversation{}, "profile_changed"), factsEff(2, impl, implFacts(1, nil)), alarmEff(3, 361000)}},
		),
		seq("names another session holds fail the agent and tell its owner",
			"names_held is retried as a store fault, so a session conflict relaunches every probe interval",
			l, launched(conv1(), ModeFile), failedBy(FactNamesHeld, "session_conflict")...),
		seq("a prompt too large to start fails the agent and tells its owner",
			"prompt_too_large is charged as a refused start, so it is tried twice more before it fails",
			l, launched(conv1(), ModeFile), failedBy(FactPromptTooLarge, "launch_refused")...),
		seq("a store that does not answer is tried again a probe interval later, uncharged, in the same mode",
			"store_unavailable re-joins the line at once, so the start is sent again in the same step",
			l, launched(conv1(), ModeFile),
			link{refused(2000, 1, FactStoreUnavailable, ""), func(s *State) {
				a := agentIn(s, impl)
				a.Proc, a.Effect, a.Deadline, a.Recover, a.RetryAt = ProcDown, 0, 0, true, 32000
				s.Holds, s.Pending = nil, nil
			}, []Effect{alarmEff(4, 32000)}},
			link{NewTick(32000), func(s *State) {
				a := agentIn(s, impl)
				a.Proc, a.Launch, a.Effect, a.Deadline, a.RetryAt, a.Told = ProcLaunching, 2, 5, 392000, 0, implFacts(2, nil)
				s.Holds = []PodHold{{Pod: podName, Agent: impl, Launch: 2, Phase: HoldStarting}}
				s.Pending = []Pending{{ID: 5, Kind: EffectStartSession}}
				s.LastSeq = 2
			}, []Effect{implStart(5, 2, ModeFile, conv1(), ""), factsEff(6, impl, implFacts(2, nil)), alarmEff(7, 392000)}},
		),
		seq("a closed lifecycle is tried again a probe interval later, uncharged",
			"lifecycle_closed is charged as a refused start",
			l, launched(conv1(), ModeFile), probedLater(FactLifecycleClosed)),
		seq("a pod that awaits its replacement is tried again a probe interval later, uncharged",
			"pod_awaits_replacement fails the agent as a refused start would at the limit",
			l, launched(conv1(), ModeFile), probedLater(FactPodAwaitsReplacement)),
		seq("the registration deadline stops the launch and charges it, and the next launch waits its backoff",
			"the registration deadline stops the launch without charging it",
			l, launched(Conversation{}, ModeSpawn),
			link{NewTick(361000), func(s *State) {
				a := agentIn(s, impl)
				a.Proc, a.Effect, a.Deadline, a.StopWhy = ProcStopping, 4, 371000, "never registered"
				a.Failures, a.RetryAt = []core.Time{361000}, 363000
				s.Holds = nil
				s.Pending = []Pending{{ID: 1, Kind: EffectStartSession}, {ID: 4, Kind: EffectStopSession}}
			}, []Effect{stopEff(4, impl, 1, "never registered"), downEff(5, impl, 1, "", false), alarmEff(6, 371000)}},
			link{NewStopped(362000, 4, StopStopped), func(s *State) {
				a := agentIn(s, impl)
				a.Proc, a.Effect, a.Deadline, a.StopWhy = ProcDown, 0, 0, ""
				s.Pending = []Pending{{ID: 1, Kind: EffectStartSession}}
			}, []Effect{alarmEff(7, 363000)}},
			link{NewTick(363000), func(s *State) {
				a := agentIn(s, impl)
				a.Proc, a.Launch, a.Effect, a.Deadline, a.RetryAt, a.Told = ProcLaunching, 2, 8, 723000, 0, implFacts(2, nil)
				s.Holds = []PodHold{{Pod: podName, Agent: impl, Launch: 2, Phase: HoldStarting}}
				s.Pending = []Pending{{ID: 1, Kind: EffectStartSession}, {ID: 8, Kind: EffectStartSession}}
				s.LastSeq = 2
			}, []Effect{implStart(8, 2, ModeSpawn, Conversation{}, ""), factsEff(9, impl, implFacts(2, nil)), alarmEff(10, 723000)}},
		),
		seq("refused starts up to the launch limit fail the agent and tell its owner once",
			"chargeLaunch at the limit leaves the agent down, so the line launches it again",
			l, launched(Conversation{}, ModeSpawn),
			link{refused(2000, 1, FactRefused, ""), func(s *State) {
				a := agentIn(s, impl)
				a.Proc, a.Effect, a.Deadline, a.Recover, a.Failures, a.RetryAt = ProcDown, 0, 0, true, []core.Time{2000}, 4000
				s.Holds, s.Pending = nil, nil
			}, []Effect{alarmEff(4, 4000)}},
			link{NewTick(4000), func(s *State) {
				a := agentIn(s, impl)
				a.Proc, a.Launch, a.Effect, a.Deadline, a.RetryAt, a.Told = ProcLaunching, 2, 5, 364000, 0, implFacts(2, nil)
				s.Holds = []PodHold{{Pod: podName, Agent: impl, Launch: 2, Phase: HoldStarting}}
				s.Pending = []Pending{{ID: 5, Kind: EffectStartSession}}
				s.LastSeq = 2
			}, []Effect{implStart(5, 2, ModeSpawn, Conversation{}, ""), factsEff(6, impl, implFacts(2, nil)), alarmEff(7, 364000)}},
			link{refused(5000, 5, FactRefused, ""), func(s *State) {
				a := agentIn(s, impl)
				a.Proc, a.Effect, a.Deadline, a.Failures, a.RetryAt = ProcDown, 0, 0, []core.Time{2000, 5000}, 9000
				s.Holds, s.Pending = nil, nil
			}, []Effect{alarmEff(8, 9000)}},
			link{NewTick(9000), func(s *State) {
				a := agentIn(s, impl)
				a.Proc, a.Launch, a.Effect, a.Deadline, a.RetryAt, a.Told = ProcLaunching, 3, 9, 369000, 0, implFacts(3, nil)
				s.Holds = []PodHold{{Pod: podName, Agent: impl, Launch: 3, Phase: HoldStarting}}
				s.Pending = []Pending{{ID: 9, Kind: EffectStartSession}}
				s.LastSeq = 3
			}, []Effect{implStart(9, 3, ModeSpawn, Conversation{}, ""), factsEff(10, impl, implFacts(3, nil)), alarmEff(11, 369000)}},
			link{refused(10000, 9, FactRefused, ""), func(s *State) {
				a := agentIn(s, impl)
				a.Proc, a.Effect, a.Deadline, a.Failures, a.Failure = ProcFailed, 0, 0, []core.Time{2000, 5000, 10000}, "launch_refused"
				a.Told = implFacts(3, func(f *Facts) { f.Recipient = false })
				s.Holds, s.Pending = nil, nil
			}, []Effect{
				tellEff(12, "failed:LEG-7/implementer:3", arch, issueKey, "launch_refused"),
				factsEff(13, impl, implFacts(3, func(f *Facts) { f.Recipient = false })), alarmEff(14, 0),
			}},
			link{NewTick(20000), nil, nil},
		),
		seq("a ready agent that dies owing work is charged a death and relaunches after its backoff",
			"a death reads no Work.Owes, so a death owing work charges nothing and relaunches at once",
			l, readyImpl(Work{}),
			link{NewWork(41000, impl, Work{Busy: true, Owes: true}), func(s *State) {
				agentIn(s, impl).Work = Work{Busy: true, Owes: true}
			}, nil},
			link{NewEnded(50000, Ended{Agent: impl, Launch: 1, Cause: "killed", OOM: true}), func(s *State) {
				a := agentIn(s, impl)
				a.Proc, a.Effect, a.Recover, a.Deaths, a.RetryAt, a.OwedSince, a.Told = ProcDown, 0, true, 1, 52000, 50000, implFacts(1, nil)
			}, []Effect{downEff(10, impl, 1, "killed", true), factsEff(11, impl, implFacts(1, nil)), alarmEff(12, 52000)}},
			link{NewTick(52000), func(s *State) {
				a := agentIn(s, impl)
				a.Proc, a.Launch, a.Effect, a.Deadline, a.Mode, a.RetryAt, a.Told = ProcLaunching, 2, 13, 412000, ModeFile, 0, implFacts(2, nil)
				s.Holds = []PodHold{{Pod: podName, Agent: impl, Launch: 2, Phase: HoldStarting}}
				s.Pending = []Pending{{ID: 13, Kind: EffectStartSession}}
				s.LastSeq = 2
			}, []Effect{implStart(13, 2, ModeFile, conv1(), ""), factsEff(14, impl, implFacts(2, nil)), alarmEff(15, 412000)}},
		),
		seq("a ready agent that dies once its wants are gone is not relaunched",
			"the line takes an agent no want of which is eligible",
			l, readyImpl(Work{Busy: true}),
			link{desire(41000, impl, "implementer", nil), func(s *State) {
				a := agentIn(s, impl)
				a.Wants, a.Told = nil, implFacts(1, func(f *Facts) { f.Ready = true })
			}, []Effect{factsEff(10, impl, implFacts(1, func(f *Facts) { f.Ready = true }))}},
			link{NewEnded(50000, Ended{Agent: impl, Launch: 1, Cause: "exited"}), func(s *State) {
				a := agentIn(s, impl)
				a.Proc, a.Effect, a.Recover, a.Told = ProcDown, 0, true, implFacts(1, nil)
			}, []Effect{downEff(11, impl, 1, "exited", false), factsEff(12, impl, implFacts(1, nil))}},
		),
		seq("the controller's automatic retries wait one, two and four minutes",
			"R0 sets Retries back to 0 at each retry, so every retry waits the first minute",
			l, controllerLaunching(),
			ctlFailed(2000, 62000, 1, 1),
			ctlRetried(62000, 422000, 6, 2, 1),
			ctlFailed(63000, 183000, 7, 2),
			ctlRetried(183000, 543000, 12, 3, 2),
			ctlFailed(184000, 424000, 13, 3),
		),
		seq("the controller's start that fails at the launch limit waits its first minute, not the backoff it waited before",
			"R4 leaves the RetryAt the agent waited out, so the controller's keeper retries it in the same step",
			l, func() State {
				a := controllerAgent()
				a.Launch, a.Recover, a.RetryAt, a.OwedSince, a.Failures, a.Mode = 2, true, 9000, 1000, []core.Time{2000, 5000}, ModeSpawn
				a.Told = ctlFacts(2, nil)
				return State{Now: 5000, Alarm: 9000, LastEffect: 6, LastSeq: 2, Agents: []Agent{a}}
			}(),
			link{NewTick(9000), func(s *State) {
				a := agentIn(s, ctlKey)
				a.Proc, a.Launch, a.Effect, a.Deadline, a.RetryAt, a.Told = ProcLaunching, 3, 7, 369000, 0, ctlFacts(3, nil)
				s.Pending = []Pending{{ID: 7, Kind: EffectStartSession}}
				s.LastSeq = 3
			}, []Effect{ctlStart(7, 3), factsEff(8, ctlKey, ctlFacts(3, nil)), alarmEff(9, 369000)}},
			link{refused(10000, 7, FactRefused, ""), func(s *State) {
				a := agentIn(s, ctlKey)
				a.Proc, a.Effect, a.Deadline, a.Failures, a.Failure, a.RetryAt = ProcFailed, 0, 0, []core.Time{2000, 5000, 10000}, "launch_refused", 70000
				a.Told = ctlFacts(3, func(f *Facts) { f.Recipient = false })
				s.Pending = nil
			}, []Effect{
				tellEff(10, "failed:controller:3", "operator", "", "launch_refused"),
				factsEff(11, ctlKey, ctlFacts(3, func(f *Facts) { f.Recipient = false })), alarmEff(12, 70000),
			}},
		),
		seq("a busy agent stopped for a stalled turn tells the delivery core why its turn was cut, and starts again",
			"stop's down carries no cause, so the delivery core cannot tell the next session its turn was cut",
			l, readyImpl(Work{Busy: true, Owes: true}),
			link{NewReplace(41000, ReplaceAsked{Agent: impl, Launch: 1, When: ReplaceNow, Reason: "its turn showed no step"}), func(s *State) {
				a := agentIn(s, impl)
				a.Proc, a.Effect, a.Deadline, a.StopWhy, a.Recover, a.OwedSince = ProcStopping, 10, 51000, "its turn showed no step", true, 41000
				a.Told = implFacts(1, nil)
				s.Pending = []Pending{{ID: 10, Kind: EffectStopSession}}
			}, []Effect{
				stopEff(10, impl, 1, "its turn showed no step"), downEff(11, impl, 1, "its turn showed no step", false),
				factsEff(12, impl, implFacts(1, nil)), alarmEff(13, 51000),
			}},
			link{NewStopped(42000, 10, StopStopped), func(s *State) {
				a := agentIn(s, impl)
				a.Proc, a.Launch, a.Effect, a.Deadline, a.StopWhy, a.Told = ProcLaunching, 2, 14, 402000, "", implFacts(2, nil)
				a.Mode = ModeFile
				s.Holds = []PodHold{{Pod: podName, Agent: impl, Launch: 2, Phase: HoldStarting}}
				s.Pending = []Pending{{ID: 14, Kind: EffectStartSession}}
				s.LastSeq = 2
			}, []Effect{implStart(14, 2, ModeFile, conv1(), ""), factsEff(15, impl, implFacts(2, nil)), alarmEff(16, 402000)}},
		),
	}
}

func TestLifecycleTableCatchesPlantedFaults(t *testing.T) {
	t.Parallel()
	requireCaught(t, lifecycleSequences(), []plant{
		dropping(EffectUp),
		dropping(EffectTell),
		dropping(EffectStopSession),
		{"keeps every effect pending once its result is applied", func(l Limits, s State, e Event) (State, []Effect) {
			got, effects := Step(l, s, e)
			got.Pending = append(got.Pending, s.Pending...)
			return got, effects
		}},
	})
}
