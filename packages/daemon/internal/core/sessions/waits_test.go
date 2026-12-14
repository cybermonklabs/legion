package sessions

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

func waiting(launch int64) Facts {
	return implFacts(launch, func(f *Facts) { f.Ready, f.Sendable, f.Waiting = true, true, true })
}

func declare(at core.Time, wait string, until core.Time) Event {
	return NewWaitDeclared(at, WaitDeclared{Wait: wait, Agent: impl, Run: "r1", For: until - at})
}

// declared is the link of the implementer's first wait w1, declared at 41000 until 101000, on
// readyImpl.
func declared() link {
	return link{declare(41000, "w1", 101000), func(s *State) {
		s.Waits = []Wait{{ID: "w1", Agent: impl, Run: "r1", WakeAt: 101000, Episode: 1}}
		s.LastEpisode = 1
		agentIn(s, impl).Told = waiting(1)
	}, []Effect{openEff(10, "w1", 1, arch, 101000), factsEff(11, impl, waiting(1))}}
}

func waitSequences() []sequence {
	l := Defaults()
	ctl := controllerAgent()
	ctl.Proc, ctl.Launch, ctl.Effect, ctl.Mode, ctl.Plugin = ProcReady, 1, 1, ModeSpawn, 50
	ctl.Work = Work{Busy: true}
	ctl.Told = ctlFacts(1, func(f *Facts) { f.Ready, f.Sendable = true, true })
	readyController := State{Now: 40000, LastEffect: 9, LastSeq: 1, Agents: []Agent{ctl}}
	ctlWaiting := ctlFacts(1, func(f *Facts) { f.Ready, f.Sendable, f.Waiting = true, true, true })
	return []sequence{
		seq("a declared wait opens its obligation owed to the issue's first owner until its time, and wait_ended closes it with its cause",
			"wait_ended removes the wait and closes nothing",
			l, readyImpl(Work{}),
			declared(),
			link{NewWaitEnded(50000, WaitEnded{Agent: impl, Cause: WaitEndedTask, Task: "t9"}), func(s *State) {
				s.Waits = nil
				agentIn(s, impl).Told = readyFacts(1)
			}, []Effect{closeEff(12, "w1", 1, WaitEndedTask), factsEff(13, impl, readyFacts(1))}},
		),
		seq("a new wait closes the agent's earlier one as new_wait, and an end that names the earlier one changes nothing",
			"a new wait takes the earlier one's place without closing it",
			l, readyImpl(Work{}),
			declared(),
			link{declare(50000, "w2", 80000), func(s *State) {
				s.Waits = []Wait{{ID: "w2", Agent: impl, Run: "r1", WakeAt: 80000, Episode: 2}}
				s.LastEpisode = 2
			}, []Effect{closeEff(12, "w1", 1, "new_wait"), openEff(13, "w2", 2, arch, 80000)}},
			link{NewWaitEnded(51000, WaitEnded{Agent: impl, Wait: "w1", Cause: WaitEndedRunEnd}), nil, nil},
		),
		seq("a wait for no time changes nothing",
			"wait_declared stores a wait of For <= 0 and opens it until its own declaration",
			l, readyImpl(Work{}),
			link{declare(41000, "w1", 41000), nil, nil},
			link{declare(42000, "w2", 41000), nil, nil},
		),
		seq("the controller's own wait is owed to the operator",
			"a wait's owner is read from an issue the controller does not have, so its wait is owed to no one",
			l, readyController,
			link{NewWaitDeclared(41000, WaitDeclared{Wait: "wc", Agent: ctlKey, For: 60000}), func(s *State) {
				s.Waits = []Wait{{ID: "wc", Agent: ctlKey, WakeAt: 101000, Episode: 1}}
				s.LastEpisode = 1
				agentIn(s, ctlKey).Told = ctlWaiting
			}, []Effect{openEff(10, "wc", 1, "operator", 101000), factsEff(11, ctlKey, ctlWaiting)}},
		),
	}
}

func TestWaitsTableCatchesPlantedFaults(t *testing.T) {
	t.Parallel()
	requireCaught(t, waitSequences(), []plant{
		dropping(EffectClose),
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
	paused := implFacts(1, func(f *Facts) { f.Ready, f.Recipient, f.Blocked, f.Waiting = true, false, BlockedPaused, true })
	return []sequence{
		seq("a wait's work point for a wanted agent wakes it and closes the wait as woken",
			"the work point removes the wait and emits no wake",
			l, readyImpl(Work{}),
			declared(),
			link{NewWorkPoint(101000, KindWait, "w1", 1), func(s *State) {
				s.Waits = nil
				agentIn(s, impl).Told = readyFacts(1)
			}, []Effect{wakeEff(12, "wait:w1", impl, "r1", "w1"), closeEff(13, "w1", 1, "woken"), factsEff(14, impl, readyFacts(1))}},
		),
		seq("a pause leaves the wait open, and its work point for the paused agent moots it",
			"the work point reads no want, so a paused agent is woken",
			l, readyImpl(Work{Busy: true}),
			declared(),
			link{NewPauseSet(42000, true), func(s *State) {
				s.Paused = true
				agentIn(s, impl).Told = paused
			}, []Effect{factsEff(12, impl, paused)}},
			link{NewWorkPoint(101000, KindWait, "w1", 1), func(s *State) {
				s.Waits = nil
				agentIn(s, impl).Told = implFacts(1, func(f *Facts) { f.Ready, f.Recipient, f.Blocked = true, false, BlockedPaused })
			}, []Effect{
				mootEff(13, "w1", 1, "not wanted"),
				factsEff(14, impl, implFacts(1, func(f *Facts) { f.Ready, f.Recipient, f.Blocked = true, false, BlockedPaused })),
			}},
		),
		seq("a work point of a wait no longer stored, or of another episode of a stored one, changes nothing",
			"the work point matches the wait by its subject alone, so an old episode's point wakes the new wait",
			l, readyImpl(Work{}),
			declared(),
			link{declare(42000, "w1", 102000), func(s *State) {
				s.Waits = []Wait{{ID: "w1", Agent: impl, Run: "r1", WakeAt: 102000, Episode: 2}}
				s.LastEpisode = 2
			}, []Effect{closeEff(12, "w1", 1, "new_wait"), openEff(13, "w1", 2, arch, 102000)}},
			link{NewWorkPoint(101000, KindWait, "w1", 1), nil, nil},
			link{NewWorkPoint(101500, KindWait, "w9", 2), nil, nil},
		),
	}
}

func TestWorkPointTableCatchesPlantedFaults(t *testing.T) {
	t.Parallel()
	requireCaught(t, workPointSequences(), []plant{
		dropping(EffectWake),
		dropping(EffectMoot),
		{"closes a woken wait as time", func(l Limits, s State, e Event) (State, []Effect) {
			got, effects := Step(l, s, e)
			for i := range effects {
				if effects[i].Kind == EffectClose && effects[i].Close.Outcome == "woken" {
					effects[i].Close.Outcome = "time"
				}
			}
			return got, effects
		}},
	})
}
